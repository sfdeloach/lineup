// Command lineup runs Lineup.
//
//	lineup seed     [-file testdata/seed.json]   load officers and base rosters into an empty database
//	lineup generate [-times 09:30,11:00] DATE   build the morning services for DATE (YYYY-MM-DD)
//	lineup publish  DATE                        publish DATE's services and queue each man's email
//	lineup serve                                serve the web pages and deliver queued email
//
// Configuration comes from flags, or from these environment variables:
//
//	LINEUP_DB         database file                  (default lineup.db)
//	LINEUP_ADDR       address to listen on           (default 127.0.0.1:8080)
//	LINEUP_BASE_URL   base of links in emails        (default http://localhost:8080)
//	LINEUP_SMTP_ADDR  SMTP server host:port          (default localhost:1025, Mailpit)
//	LINEUP_FROM       From address                   (default Lineup <lineup@example.org>)
//	LINEUP_REPLY_TO   Reply-To address (NOT-7)       (default Church Office <office@example.org>)
//
// Real addresses belong in a git-ignored .env or *.local.* file, never in
// the repository (NFR-14).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/mail"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/sfdeloach/lineup/internal/db"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/seed"
	"github.com/sfdeloach/lineup/internal/web"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

const usage = `usage: lineup <command> [flags]

commands:
  seed      load officers and base rosters into an empty database
  generate  build the morning services for a date: lineup generate 2027-01-03
  publish   publish a date's services and queue each man's email
  serve     serve the web pages and deliver queued email

settings (flags override; run 'lineup <command> -h' for flags):
  LINEUP_DB         database file             (default lineup.db)
  LINEUP_ADDR       address to listen on      (default 127.0.0.1:8080)
  LINEUP_BASE_URL   base of links in emails   (default http://localhost:8080)
  LINEUP_SMTP_ADDR  SMTP server host:port     (default localhost:1025, Mailpit)
  LINEUP_FROM       From address              (default Lineup <lineup@example.org>)
  LINEUP_REPLY_TO   Reply-To address          (default Church Office <office@example.org>)
`

// config is shared by all commands.
type config struct {
	DB, Addr, BaseURL, SMTPAddr, From, ReplyTo string
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func (c *config) flags(fs *flag.FlagSet) {
	fs.StringVar(&c.DB, "db", env("LINEUP_DB", "lineup.db"), "database file")
	fs.StringVar(&c.Addr, "addr", env("LINEUP_ADDR", "127.0.0.1:8080"), "address to listen on")
	fs.StringVar(&c.BaseURL, "base-url", env("LINEUP_BASE_URL", "http://localhost:8080"), "base URL for links in emails")
	fs.StringVar(&c.SMTPAddr, "smtp", env("LINEUP_SMTP_ADDR", "localhost:1025"), "SMTP server host:port")
	fs.StringVar(&c.From, "from", env("LINEUP_FROM", "Lineup <lineup@example.org>"), "From address")
	fs.StringVar(&c.ReplyTo, "reply-to", env("LINEUP_REPLY_TO", "Church Office <office@example.org>"), "Reply-To address")
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	cmd, args := args[0], args[1:]
	fs := flag.NewFlagSet("lineup "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	var c config
	c.flags(fs)
	seedFile := "testdata/seed.json"
	times := strings.Join(lineup.DefaultMorningTimes, ",")
	switch cmd {
	case "seed":
		fs.StringVar(&seedFile, "file", seedFile, "seed file")
	case "generate":
		fs.StringVar(&times, "times", times, "start times of the 1st and 2nd services, HH:MM,HH:MM")
	case "publish", "serve":
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "lineup: unknown command %q\n\n%s", cmd, usage)
		return 2
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}

	var err error
	switch cmd {
	case "seed":
		err = cmdSeed(ctx, c, seedFile, stdout)
	case "generate":
		err = cmdGenerate(ctx, c, fs.Args(), strings.Split(times, ","), stdout)
	case "publish":
		err = cmdPublish(ctx, c, fs.Args(), stdout)
	case "serve":
		err = cmdServe(ctx, c, stderr)
	}
	if err != nil {
		fmt.Fprintf(stderr, "lineup %s: %v\n", cmd, err)
		return 1
	}
	return 0
}

func oneDate(args []string) (time.Time, error) {
	if len(args) != 1 {
		return time.Time{}, errors.New("want one date, YYYY-MM-DD")
	}
	return lineup.ParseDate(args[0])
}

func cmdSeed(ctx context.Context, c config, file string, out io.Writer) error {
	d, err := db.OpenMigrated(ctx, c.DB)
	if err != nil {
		return err
	}
	defer d.Close()
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := seed.Load(ctx, d, f); err != nil {
		return err
	}
	fmt.Fprintf(out, "Seeded %s from %s.\n", c.DB, file)
	return nil
}

func cmdGenerate(ctx context.Context, c config, args, times []string, out io.Writer) error {
	date, err := oneDate(args)
	if err != nil {
		return err
	}
	d, err := db.OpenMigrated(ctx, c.DB)
	if err != nil {
		return err
	}
	defer d.Close()
	ss, err := lineup.GenerateMorning(ctx, d, date, times)
	if err != nil {
		return err
	}
	for _, s := range ss {
		as, err := lineup.Assignments(ctx, d, s.ID)
		if err != nil {
			return err
		}
		open := 0
		for _, a := range as {
			if a.State == lineup.Open {
				open++
			}
		}
		fmt.Fprintf(out, "Generated %s service %d at %s (Team %s): %d positions, %d open.\n",
			s.Date, s.ServiceNo, s.StartTime, s.DeaconTeam, len(as), open)
	}
	return nil
}

func cmdPublish(ctx context.Context, c config, args []string, out io.Writer) error {
	date, err := oneDate(args)
	if err != nil {
		return err
	}
	d, err := db.OpenMigrated(ctx, c.DB)
	if err != nil {
		return err
	}
	defer d.Close()
	n, err := flow.Publish(ctx, d, date.Format(lineup.DateLayout), time.Now())
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Published %s; queued %d emails. Run 'lineup serve' to send them.\n", date.Format(lineup.DateLayout), n)
	return nil
}

func cmdServe(ctx context.Context, c config, logOut io.Writer) error {
	log := slog.New(slog.NewTextHandler(logOut, nil))
	from, err := mail.ParseAddress(c.From)
	if err != nil {
		return fmt.Errorf("from address: %w", err)
	}
	replyTo, err := mail.ParseAddress(c.ReplyTo)
	if err != nil {
		return fmt.Errorf("reply-to address: %w", err)
	}
	d, err := db.OpenMigrated(ctx, c.DB)
	if err != nil {
		return err
	}
	defer d.Close()

	w := &outbox.Worker{
		DB:       d,
		Renderer: notice.Composer{BaseURL: strings.TrimRight(c.BaseURL, "/")},
		Senders:  map[string]outbox.Sender{outbox.Email: outbox.SMTPSender{Addr: c.SMTPAddr, From: *from, ReplyTo: *replyTo}},
		Log:      log,
	}
	workerDone := make(chan error, 1)
	go func() { workerDone <- w.Run(ctx, 5*time.Second) }()

	srv := &http.Server{
		Addr:              c.Addr,
		Handler:           (&web.Server{DB: d, Log: log}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()
	log.Info("lineup serving", "addr", c.Addr, "admin", "http://"+c.Addr+"/admin", "smtp", c.SMTPAddr)

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	return <-workerDone
}
