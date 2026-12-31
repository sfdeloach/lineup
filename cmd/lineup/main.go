// Command lineup runs Lineup.
//
//	lineup seed     [-file testdata/seed.json]  load officers and base rosters into an empty database
//	lineup officers check|import FILE           check the real officer list (CSV), or load it, once (OFF-10)
//	lineup admin    [-name NAME] EMAIL          make someone an administrator, such as the first (ACC-3)
//	lineup generate [-times 09:30,11:00] DATE   build the morning services for DATE (YYYY-MM-DD)
//	lineup publish  DATE                        publish DATE's services and queue each man's email
//	lineup serve                                serve the web pages, run scheduled jobs, deliver email
//	lineup settings [set KEY VALUE]             list or change a setting (CAL-8)
//	lineup pause | resume                       hold or release all outgoing messages (NFR-9)
//	lineup jobs                                 list scheduled jobs and when they run
//	lineup alerts [ack ID]                      list the administrator's open alerts, or mark one seen
//	lineup totp reset EMAIL                     remove someone's authenticator app (a lost phone)
//	lineup totp keygen                          make the key that seals authenticator secrets (once)
//	lineup totp rekey -new-key NEW              seal every authenticator secret again with a new key
//
// Configuration comes from flags, or from these environment variables:
//
//	LINEUP_DB         database file                  (default lineup.db)
//	LINEUP_ADDR       address to listen on           (default 127.0.0.1:8080)
//	LINEUP_BASE_URL   base of links in emails        (default http://localhost:8080)
//	LINEUP_SMTP_ADDR  SMTP server host:port          (default localhost:1025, Mailpit)
//	LINEUP_FROM       From address                   (default Lineup <lineup@example.org>)
//	LINEUP_REPLY_TO   Reply-To address (NOT-7)       (default Church Office <office@example.org>)
//	LINEUP_TRUSTED_PROXY  the proxy's address (Caddy), whose X-Forwarded-For names the client (default none)
//	LINEUP_BACKUP_DIR       directory for backups (default backups)
//	LINEUP_BACKUP_KEY_FILE  backup key file, owner-only (no default)
//	LINEUP_TOTP_KEY_FILE    key file sealing authenticator secrets, owner-only (no default; serve needs it)
//	LINEUP_HEARTBEAT_URL         ping URL of the outside check on scheduled jobs (NFR-10; no default)
//	LINEUP_BACKUP_HEARTBEAT_URL  ping URL of the outside check on the nightly backup (no default)
//	LINEUP_SES_TOPIC_ARN  the SNS topic SES reports bounces and complaints to (NOT-9; no default: off)
//	LINEUP_SMTP_USER, LINEUP_SMTP_PASSWORD  SMTP credentials, such as SES's (both or neither; no default: none)
//
// The heartbeat URLs and SMTP credentials are secrets (anyone holding a
// ping URL can fake a heartbeat), so they are read from the environment
// only, never from a flag, and never logged. On the server they live in
// one root-only environment file read by systemd; see the README. Real addresses belong in a git-ignored .env or *.local.* file, never in
// the repository (NFR-14).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/sfdeloach/lineup/internal/access"
	"github.com/sfdeloach/lineup/internal/admin"
	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/audit"
	"github.com/sfdeloach/lineup/internal/auth"
	"github.com/sfdeloach/lineup/internal/backup"
	"github.com/sfdeloach/lineup/internal/bounce"
	"github.com/sfdeloach/lineup/internal/calendar"
	"github.com/sfdeloach/lineup/internal/db"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/heartbeat"
	"github.com/sfdeloach/lineup/internal/keyfile"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/logging"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/officer"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/person"
	"github.com/sfdeloach/lineup/internal/scheduler"
	"github.com/sfdeloach/lineup/internal/seed"
	"github.com/sfdeloach/lineup/internal/settings"
	"github.com/sfdeloach/lineup/internal/sheet"
	"github.com/sfdeloach/lineup/internal/staff"
	"github.com/sfdeloach/lineup/internal/totp"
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
  officers  load the real officer list from a CSV file, once, into a database with no officers:
            lineup officers import FILE
            list every problem in the file first, changing nothing: lineup officers check FILE
  admin     make an officer or staff member an administrator: lineup admin EMAIL
            add a staff member as an administrator: lineup admin -name "NAME" EMAIL
  calendar  list a year's Communion dates as they stand: lineup calendar 2027
  generate  build the morning services for a date by hand: lineup generate 2027-01-03
            (serve generates them from the calendar 14 days ahead on its own)
  publish   publish a date's services and queue each man's email
  serve     serve the web pages, run scheduled jobs and deliver queued email
  settings  list settings, or change one: lineup settings set publish_days 10
  pause     hold every outgoing message in the outbox
  resume    send held messages again
  jobs      list scheduled jobs and when they run (nothing is sent)
  alerts    list open alerts, or mark one seen: lineup alerts ack 3
  audit     list the latest changes to people, roles, leads, rosters, the calendar and settings
  totp      reset an administrator's authenticator app after a lost phone: lineup totp reset EMAIL
            (he sets it up again at his next sign-in; for the last administrator, this is the only way)
            make the key that seals authenticator secrets (once): lineup totp keygen
            move every authenticator secret to a new key: lineup totp rekey -new-key NEW
  backup    make one encrypted backup of the database (run nightly by a systemd timer), and delete
            local backups older than records_days: lineup backup
            make a new backup key file (once): lineup backup keygen
  restore   decrypt a backup into a new database and check it: lineup restore -backup FILE -to NEW.db

settings (flags override; run 'lineup <command> -h' for flags):
  LINEUP_DB         database file             (default lineup.db)
  LINEUP_ADDR       address to listen on      (default 127.0.0.1:8080)
  LINEUP_BASE_URL   base of links in emails   (default http://localhost:8080)
  LINEUP_SMTP_ADDR  SMTP server host:port     (default localhost:1025, Mailpit)
  LINEUP_FROM       From address              (default Lineup <lineup@example.org>)
  LINEUP_REPLY_TO   Reply-To address          (default Church Office <office@example.org>)
  LINEUP_TRUSTED_PROXY  the proxy in front, such as 127.0.0.1 for Caddy (default none)
  LINEUP_BACKUP_DIR       directory for backups    (default backups)
  LINEUP_BACKUP_KEY_FILE  backup key file, owner-only (no default; keep a copy in the break-glass envelope)
  LINEUP_TOTP_KEY_FILE    key file sealing administrators' authenticator secrets, owner-only
                          (no default; serve won't start without it)

environment only (secrets: never put them on a command line or in the repository):
  LINEUP_HEARTBEAT_URL         ping URL of the outside check on scheduled jobs; serve pings it
                               after a good tick, at most every 5 minutes (no default: no pings)
  LINEUP_BACKUP_HEARTBEAT_URL  ping URL of the outside check on the nightly backup; backup pings it
                               when done, and <url>/fail when it fails (no default: no pings)
  LINEUP_SES_TOPIC_ARN         the SNS topic SES reports bounces and complaints to; serve takes
                               signed posts from it at POST /sns/ses (no default: off)
  LINEUP_SMTP_USER             SMTP user name, such as SES's SMTP credentials; with it, the
  LINEUP_SMTP_PASSWORD         password. Both or neither. With them, Lineup sends only over
                               STARTTLS, except to a server on this machine (no default: none)
`

// config is shared by all commands.
type config struct {
	DB, Addr, BaseURL, SMTPAddr, From, ReplyTo, TrustedProxy string
	BackupDir, KeyFile, TOTPKeyFile                          string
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
	fs.StringVar(&c.TrustedProxy, "trusted-proxy", env("LINEUP_TRUSTED_PROXY", ""), "address of the proxy in front, whose X-Forwarded-For is trusted")
	fs.StringVar(&c.BackupDir, "dir", env("LINEUP_BACKUP_DIR", "backups"), "directory for backups")
	fs.StringVar(&c.KeyFile, "key", env("LINEUP_BACKUP_KEY_FILE", ""), "backup key file")
	fs.StringVar(&c.TOTPKeyFile, "totp-key", env(envTOTPKey, ""), "key file sealing authenticator secrets")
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
	var from, to, newKey, name string
	times := strings.Join(lineup.DefaultMorningTimes, ",")
	switch cmd {
	case "seed":
		fs.StringVar(&seedFile, "file", seedFile, "seed file")
	case "generate":
		fs.StringVar(&times, "times", times, "start times of the 1st and 2nd services, HH:MM,HH:MM")
	case "publish", "serve", "settings", "pause", "resume", "jobs", "alerts", "audit", "calendar", "backup", "officers":
	case "admin":
		fs.StringVar(&name, "name", "", "add a staff member with this name")
	case "totp":
		fs.StringVar(&newKey, "new-key", "", "rekey: the new key file")
	case "restore":
		fs.StringVar(&from, "backup", "", "the backup file to restore")
		fs.StringVar(&to, "to", "", "the new database file to restore into (must not exist)")
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "lineup: unknown command %q\n\n%s", cmd, usage)
		return 2
	}
	// A subcommand before the flags: lineup backup keygen -key FILE.
	keygen := cmd == "backup" && len(args) > 0 && args[0] == "keygen"
	if keygen {
		args = args[1:]
	}
	// Likewise lineup totp rekey -new-key NEW and lineup officers check
	// -db F FILE; lineup totp -db F reset EMAIL still works.
	var sub string
	if (cmd == "totp" || cmd == "officers") && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}

	subArgs := fs.Args()
	if sub != "" {
		subArgs = append([]string{sub}, subArgs...)
	}

	var err error
	switch cmd {
	case "officers":
		err = cmdOfficers(ctx, c, subArgs, stdout)
	case "admin":
		err = cmdAdmin(ctx, c, name, fs.Args(), stdout)
	case "seed":
		err = cmdSeed(ctx, c, seedFile, stdout)
	case "generate":
		err = cmdGenerate(ctx, c, fs.Args(), strings.Split(times, ","), stdout)
	case "publish":
		err = cmdPublish(ctx, c, fs.Args(), stdout)
	case "serve":
		err = cmdServe(ctx, c, stderr)
	case "settings":
		err = cmdSettings(ctx, c, fs.Args(), stdout)
	case "pause", "resume":
		err = cmdPause(ctx, c, cmd == "pause", stdout)
	case "jobs":
		err = cmdJobs(ctx, c, stdout)
	case "alerts":
		err = cmdAlerts(ctx, c, fs.Args(), stdout)
	case "audit":
		err = cmdAudit(ctx, c, stdout)
	case "calendar":
		err = cmdCalendar(ctx, c, fs.Args(), stdout)
	case "totp":
		err = cmdTOTP(ctx, c, subArgs, newKey, stdout)
	case "backup":
		err = cmdBackup(ctx, c, keygen, fs.Args(), stdout, stderr)
	case "restore":
		err = cmdRestore(ctx, c, from, to, fs.Args(), stdout)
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

// cmdCalendar lists a year's occasions: the rule, with Ligonier Sunday
// and the administrator's changes (CAL-1 to CAL-4). Nothing changes.
func cmdCalendar(ctx context.Context, c config, args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("want one year, such as 2027")
	}
	year, err := strconv.Atoi(args[0])
	if err != nil || year < 2000 || year > 2199 {
		return fmt.Errorf("year %q: want a year such as 2027", args[0])
	}
	d, err := db.OpenMigrated(ctx, c.DB)
	if err != nil {
		return err
	}
	defer d.Close()
	set, err := settings.Load(ctx, d)
	if err != nil {
		return err
	}
	os, err := calendar.Effective(ctx, d, set.Calendar, fmt.Sprintf("%d-01-01", year), fmt.Sprintf("%d-12-31", year))
	if err != nil {
		return err
	}
	if lig, err := calendar.Ligonier(ctx, d, year); err != nil {
		return err
	} else if lig != "" {
		fmt.Fprintf(out, "Ligonier Sunday %d: %s\n", year, lig)
	} else {
		fmt.Fprintf(out, "Ligonier Sunday %d: not entered\n", year)
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "DATE\tDAY\tSERVICE\tTIMES\tFROM")
	for _, o := range os {
		t, _ := lineup.ParseDate(o.Date)
		times := strings.Join(o.Times, ", ")
		if o.Source == calendar.Cancelled {
			times = "—"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", o.Date, t.Format("Mon"), o.Name(), times, o.Source)
	}
	return tw.Flush()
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

// cmdOfficers checks the real officer list, or loads it (OFF-10). What
// it prints never names anyone or repeats a cell: line numbers, columns
// and counts only.
func cmdOfficers(ctx context.Context, c config, args []string, out io.Writer) error {
	if len(args) != 2 || (args[0] != "check" && args[0] != "import") {
		return errors.New("want: check FILE, or import FILE")
	}
	checkOnly := args[0] == "check"
	f, err := os.Open(args[1])
	if err != nil {
		return err
	}
	defer f.Close()
	rows, ps, err := sheet.Read(f)
	if err != nil {
		return err
	}
	d, err := db.OpenMigrated(ctx, c.DB)
	if err != nil {
		return err
	}
	defer d.Close()
	// Rows with problems of their own can't be tried against the database.
	bad := map[int]bool{}
	for _, p := range ps {
		bad[p.Line] = true
	}
	var good []sheet.Row
	for _, r := range rows {
		if !bad[r.Line] {
			good = append(good, r)
		}
	}
	more, err := admin.ImportOfficers(ctx, d, admin.Actor{By: actorCLI}, good, checkOnly || len(ps) > 0, time.Now())
	if err != nil {
		return err
	}
	if ps = append(ps, more...); len(ps) > 0 {
		sort.SliceStable(ps, func(i, j int) bool { return ps[i].Line < ps[j].Line })
		for _, p := range ps {
			fmt.Fprintln(out, p)
		}
		return fmt.Errorf("%d to fix; nothing was loaded", len(ps))
	}
	var te, re, a, b, inactive int
	for _, r := range rows {
		switch o := r.Officer; {
		case o.Office == officer.TE:
			te++
		case o.Office == officer.RE:
			re++
		case o.Team == "A":
			a++
		default:
			b++
		}
		if !r.Officer.Active {
			inactive++
		}
	}
	fmt.Fprintf(out, "Officers: %d. Pastors (TE): %d. Elders (RE): %d. Deacons: %d on Team A, %d on Team B. Inactive: %d.\n",
		len(rows), te, re, a, b, inactive)
	if checkOnly {
		fmt.Fprintln(out, "No problems found. Nothing was loaded: to load them, run lineup officers import with the same file.")
		return nil
	}
	fmt.Fprintln(out, "Loaded. The evening rotation starts in the file's order; change it on the Rotation screen.\n"+
		"Now delete the file: it holds everyone's contact details.")
	return nil
}

// cmdAdmin makes someone an administrator (ACC-3): how a new database
// gets its first, and the way back in if the only one can't sign in.
func cmdAdmin(ctx context.Context, c config, name string, args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New(`want: EMAIL, or -name "NAME" EMAIL to add a staff member`)
	}
	d, err := db.OpenMigrated(ctx, c.DB)
	if err != nil {
		return err
	}
	defer d.Close()
	by, now := admin.Actor{By: actorCLI}, time.Now()
	p, err := person.ByEmail(ctx, d, args[0])
	switch {
	case errors.Is(err, person.ErrNotFound) && name == "":
		return errors.New(`nobody in Lineup has that address; to add a staff member, give -name "NAME"`)
	case errors.Is(err, person.ErrNotFound):
		s, err := admin.AddAdmin(ctx, d, by, staff.Staff{Name: name, Email: args[0]}, now)
		if err != nil {
			return err
		}
		p.Name = s.Name
	case err != nil:
		return err
	case name != "":
		return errors.New("someone in Lineup already has that address; to make them an administrator, leave out -name")
	case !p.Active:
		return fmt.Errorf("%s is inactive; reactivate them first", p.Name)
	default:
		has, err := access.Has(ctx, d, p.Ref, access.Admin)
		if err != nil {
			return err
		}
		if has {
			fmt.Fprintf(out, "%s is already an administrator. Nothing was changed.\n", p.Name)
			return nil
		}
		if err := admin.Grant(ctx, d, by, p.Ref, access.Admin, now); err != nil {
			return err
		}
	}
	fmt.Fprintf(out, "%s is now an administrator. They sign in by email link and set up an authenticator app the first time.\n", p.Name)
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

// actorCLI marks changes made from the command line: whoever can run it
// has signed in to the server itself.
const actorCLI = "cli"

func cmdSettings(ctx context.Context, c config, args []string, out io.Writer) error {
	d, err := db.OpenMigrated(ctx, c.DB)
	if err != nil {
		return err
	}
	defer d.Close()
	switch {
	case len(args) == 0:
		es, err := settings.List(ctx, d)
		if err != nil {
			return err
		}
		for _, e := range es {
			from := "default"
			if !e.Default {
				from = "set " + e.UpdatedAt + " by " + e.UpdatedBy
			}
			fmt.Fprintf(out, "%-16s %-6s  %s (%s)\n", e.Key, e.Value, settings.Help[e.Key], from)
		}
		return nil
	case len(args) == 3 && args[0] == "set":
		if err := settings.Set(ctx, d, args[1], args[2], actorCLI); err != nil {
			return err
		}
		fmt.Fprintf(out, "Set %s = %s.\n", args[1], args[2])
		return nil
	}
	return errors.New("want no arguments, or: set KEY VALUE")
}

func cmdPause(ctx context.Context, c config, pause bool, out io.Writer) error {
	d, err := db.OpenMigrated(ctx, c.DB)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := settings.SetPaused(ctx, d, pause, actorCLI); err != nil {
		return err
	}
	if pause {
		fmt.Fprintln(out, "Paused: messages are held in the outbox. Scheduled jobs still run. 'lineup resume' sends them.")
	} else {
		fmt.Fprintln(out, "Resumed: held messages will be sent, except any that no longer apply.")
	}
	return nil
}

func cmdJobs(ctx context.Context, c config, out io.Writer) error {
	d, err := db.OpenMigrated(ctx, c.DB)
	if err != nil {
		return err
	}
	defer d.Close()
	now := time.Now()
	if err := scheduler.Plan(ctx, d, now); err != nil {
		return err
	}
	js, err := scheduler.List(ctx, d, now.In(lineup.Zone).Format(lineup.DateLayout))
	if err != nil {
		return err
	}
	if len(js) == 0 {
		fmt.Fprintln(out, "No scheduled jobs. Generate a service first: lineup generate YYYY-MM-DD")
	}
	for _, j := range js {
		fmt.Fprintf(out, "%s %s service %d  %-8s  %s  %-7s %s\n", j.Service.Date, j.Service.Format, j.Service.ServiceNo,
			j.Kind, j.DueAt.In(lineup.Zone).Format("Mon Jan 2 3:04 pm MST"), j.Status, j.Note)
	}
	if s, err := settings.Load(ctx, d); err == nil && s.Paused {
		fmt.Fprintln(out, "Messages are paused: jobs run, but nothing is sent until 'lineup resume'.")
	}
	return nil
}

func cmdAlerts(ctx context.Context, c config, args []string, out io.Writer) error {
	d, err := db.OpenMigrated(ctx, c.DB)
	if err != nil {
		return err
	}
	defer d.Close()
	switch {
	case len(args) == 0:
		as, err := alert.Open(ctx, d)
		if err != nil {
			return err
		}
		if len(as) == 0 {
			fmt.Fprintln(out, "No open alerts.")
		}
		for _, a := range as {
			fmt.Fprintf(out, "%d  %s  %s\n", a.ID, a.CreatedAt.In(lineup.Zone).Format("Mon Jan 2 3:04 pm"), a.Message)
		}
		return nil
	case len(args) == 2 && args[0] == "ack":
		id, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil {
			return fmt.Errorf("alert ID %q: want a number", args[1])
		}
		if err := alert.Ack(ctx, d, id, actorCLI, time.Now()); err != nil {
			return err
		}
		fmt.Fprintf(out, "Alert %d marked seen.\n", id)
		return nil
	}
	return errors.New("want no arguments, or: ack ID")
}

// cmdTOTP resets someone's authenticator app (ACC-6): the break-glass
// path when the last administrator has lost his phone and his recovery
// codes (NFR-5). It needs the server, so it needs the server's own
// two-step sign-in.
func cmdTOTP(ctx context.Context, c config, args []string, newKey string, out io.Writer) error {
	switch {
	case len(args) == 1 && args[0] == "keygen":
		if c.TOTPKeyFile == "" {
			return errors.New("give the new key file's path: -totp-key or " + envTOTPKey)
		}
		if err := keyfile.Generate(c.TOTPKeyFile); err != nil {
			return err
		}
		fmt.Fprintln(out, "Made a new TOTP key, readable by you only. It needn't go in the break-glass envelope: "+
			"if it is lost, reset each administrator's app (lineup totp reset EMAIL).")
		return nil
	case len(args) == 1 && args[0] == "rekey":
		return cmdTOTPRekey(ctx, c, newKey, out)
	case len(args) == 2 && args[0] == "reset":
	default:
		return errors.New("want: reset EMAIL, keygen, or rekey -new-key NEW")
	}
	d, err := db.OpenMigrated(ctx, c.DB)
	if err != nil {
		return err
	}
	defer d.Close()
	p, err := person.ByEmail(ctx, d, args[1])
	if errors.Is(err, person.ErrNotFound) {
		return fmt.Errorf("nobody in Lineup has the address %s", args[1])
	}
	if err != nil {
		return err
	}
	had, err := admin.ResetTOTP(ctx, d, admin.Actor{By: actorCLI}, p.Ref, time.Now())
	if err != nil {
		return err
	}
	if !had {
		fmt.Fprintf(out, "%s had no authenticator app. Signed out everywhere.\n", p.Name)
		return nil
	}
	fmt.Fprintf(out, "Removed %s's authenticator app and recovery codes, and signed them out everywhere.\n"+
		"At their next sign-in by email link they set up the app again.\n", p.Name)
	return nil
}

// cmdTOTPRekey seals every authenticator secret again with a new key
// (ACC-6), in one transaction: all or nothing.
func cmdTOTPRekey(ctx context.Context, c config, newKey string, out io.Writer) error {
	if newKey == "" {
		return errors.New("give the new key file: -new-key NEW (make it first: lineup totp keygen -totp-key NEW)")
	}
	oldK, err := readTOTPKey(c.TOTPKeyFile)
	if err != nil {
		return err
	}
	newK, err := keyfile.Read(newKey, "-new-key")
	if err != nil {
		return fmt.Errorf("new TOTP key: %w", err)
	}
	if oldK == newK {
		return errors.New("the new key is the same as the current one")
	}
	d, err := db.OpenMigrated(ctx, c.DB)
	if err != nil {
		return err
	}
	defer d.Close()
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	n, err := auth.Rekey(ctx, tx, totp.NewBox(oldK), totp.NewBox(newK))
	if err != nil {
		return fmt.Errorf("%w; nothing was changed", err)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	fmt.Fprintf(out, "Sealed %d authenticator apps with the new key. Now set %s to the new key file and restart Lineup;\n"+
		"until then nobody can pass the app step. Then delete the old key file.\n", n, envTOTPKey)
	return nil
}

// readTOTPKey reads the key sealing authenticator secrets (ACC-6).
func readTOTPKey(path string) (keyfile.Key, error) {
	k, err := keyfile.Read(path, envTOTPKey+" or -totp-key")
	if err != nil {
		return k, fmt.Errorf("TOTP key: %w (make one with: lineup totp keygen)", err)
	}
	return k, nil
}

// smtpAuth is the SMTP sender's credentials from the environment: both
// or neither. They are never logged.
func smtpAuth(addr string) (smtp.Auth, error) {
	user, pass := os.Getenv(envSMTPUser), os.Getenv(envSMTPPassword)
	if (user == "") != (pass == "") {
		return nil, errors.New("set both " + envSMTPUser + " and " + envSMTPPassword + ", or neither")
	}
	if user == "" {
		return nil, nil
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("smtp address: %w", err)
	}
	return smtp.PlainAuth("", user, pass, host), nil
}

// cmdAudit lists the latest audit entries (ACC-8), newest first, names only.
func cmdAudit(ctx context.Context, c config, out io.Writer) error {
	d, err := db.OpenMigrated(ctx, c.DB)
	if err != nil {
		return err
	}
	defer d.Close()
	es, err := audit.List(ctx, d, 50)
	if err != nil {
		return err
	}
	if len(es) == 0 {
		fmt.Fprintln(out, "No changes recorded yet.")
	}
	for _, e := range es {
		by := e.Actor
		if e.OnBehalfOf != "" {
			by += " for " + e.OnBehalfOf
		}
		line := fmt.Sprintf("%s  %-9s %s %s: %s", e.At.In(lineup.Zone).Format("Mon Jan 2 2006 3:04 pm"), by, e.Kind, e.Subject, e.Action)
		if e.Detail != "" {
			line += " (" + e.Detail + ")"
		}
		fmt.Fprintln(out, line)
	}
	return nil
}

func cmdServe(ctx context.Context, c config, logOut io.Writer) error {
	log := logging.New(logOut) // scrubs addresses, numbers and tokens
	from, err := mail.ParseAddress(c.From)
	if err != nil {
		return fmt.Errorf("from address: %w", err)
	}
	replyTo, err := mail.ParseAddress(c.ReplyTo)
	if err != nil {
		return fmt.Errorf("reply-to address: %w", err)
	}
	// Bounce and complaint reports from SES, posted by SNS (NOT-9). The
	// topic's ARN holds the account ID, so it comes from the environment
	// only.
	topic := os.Getenv(envSESTopic)
	if topic != "" && !bounce.ValidTopic(topic) {
		return errors.New(envSESTopic + " is not an SNS topic ARN")
	}
	// The key sealing administrators' authenticator secrets (ACC-6).
	// Without it nobody could pass the app step, so serve doesn't start.
	tk, err := readTOTPKey(c.TOTPKeyFile)
	if err != nil {
		return err
	}
	box := totp.NewBox(tk)
	smtpCreds, err := smtpAuth(c.SMTPAddr)
	if err != nil {
		return err
	}
	d, err := db.OpenMigrated(ctx, c.DB)
	if err != nil {
		return err
	}
	defer d.Close()
	if n, err := auth.SealedWithOther(ctx, d, box); err != nil {
		return err
	} else if n > 0 {
		log.Error(fmt.Sprintf("%d authenticator apps were sealed with another TOTP key: those administrators can't pass the app step. "+
			"Set %s to the key that sealed them, or reset each app (lineup totp reset EMAIL)", n, envTOTPKey))
	}

	w := &outbox.Worker{
		DB:       d,
		Renderer: notice.Composer{BaseURL: strings.TrimRight(c.BaseURL, "/")},
		Senders:  map[string]outbox.Sender{outbox.Email: outbox.SMTPSender{Addr: c.SMTPAddr, From: *from, ReplyTo: *replyTo, Auth: smtpCreds}},
		Hold:     settings.Hold(d), // NFR-9
		Unheld:   []string{notice.KindSignIn},
		Log:      log,
	}
	workerDone := make(chan error, 1)
	go func() { workerDone <- w.Run(ctx, 5*time.Second) }()

	// The outside heartbeat (NFR-10): pinged after a good tick, at most
	// every 5 minutes. If ticks fail or serve stops, the pings stop and
	// the check alerts the administrator after its grace period.
	hb := &heartbeat.Pinger{URL: os.Getenv(envHeartbeat), Every: 5 * time.Minute}
	sched := &scheduler.Scheduler{DB: d, Runs: flow.Jobs(), Log: log,
		Prepare: flow.Prepare(d), Sweep: flow.Sweep(d, log),
		OK: func(ctx context.Context, now time.Time) {
			if err := hb.OK(ctx, now); err != nil {
				log.Warn("heartbeat ping failed", "check", "jobs", "err", err)
			}
		}}
	schedDone := make(chan error, 1)
	go func() { schedDone <- sched.Loop(ctx, time.Minute) }()

	site := &web.Server{DB: d, Log: log, TOTP: box, BaseURL: strings.TrimRight(c.BaseURL, "/"), TrustedProxy: c.TrustedProxy}
	if topic != "" {
		site.Bounces = &bounce.Verifier{TopicARN: topic}
	}
	srv := &http.Server{
		Addr:              c.Addr,
		Handler:           site.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()
	log.Info("lineup serving", "addr", c.Addr, "sign-in", strings.TrimRight(c.BaseURL, "/")+"/signin", "smtp", c.SMTPAddr)
	if smtpCreds != nil {
		log.Info("smtp auth on (STARTTLS required)")
	} else {
		log.Info("smtp auth off")
	}
	if site.Bounces == nil {
		log.Info("bounce reports off: " + envSESTopic + " is not set")
	} else {
		log.Info("bounce reports on", "route", "POST /sns/ses")
	}
	if !hb.Enabled() {
		log.Info("heartbeat off: " + envHeartbeat + " is not set")
	} else {
		log.Info("heartbeat on", "check", "jobs", "every", hb.Every)
	}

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
	err = errors.Join(<-workerDone, <-schedDone)
	log.Info("lineup stopped")
	return err
}

// The heartbeat URLs' environment variables. They are secrets, so there
// are no flags for them (a flag shows in the process list).
const (
	envHeartbeat       = "LINEUP_HEARTBEAT_URL"
	envBackupHeartbeat = "LINEUP_BACKUP_HEARTBEAT_URL"
	envSESTopic        = "LINEUP_SES_TOPIC_ARN"
	envSMTPUser        = "LINEUP_SMTP_USER"
	envSMTPPassword    = "LINEUP_SMTP_PASSWORD"
	envTOTPKey         = "LINEUP_TOTP_KEY_FILE"
)

// cmdBackup makes one encrypted backup (NFR-3), or with "keygen" a new
// key file. A systemd timer runs it nightly; its exit status and the
// backups table tell whether it worked, and a failure raises an alert.
// It then pings the backup's outside heartbeat, or its /fail endpoint
// on any failure (NFR-10). A ping that fails is logged to errOut and
// changes nothing else: not the exit status, not the backups table.
func cmdBackup(ctx context.Context, c config, keygen bool, args []string, out, errOut io.Writer) error {
	if len(args) != 0 {
		return errors.New("want no arguments but the flags, or keygen")
	}
	if keygen {
		if c.KeyFile == "" {
			return errors.New("give the new key file's path: -key or LINEUP_BACKUP_KEY_FILE")
		}
		if err := backup.Keygen(c.KeyFile); err != nil {
			return err
		}
		fmt.Fprintln(out, "Made a new backup key, readable by you only. Keep a copy in the break-glass envelope: without it no backup can be restored.")
		return nil
	}
	err := makeBackup(ctx, c, out)
	hb := &heartbeat.Pinger{URL: os.Getenv(envBackupHeartbeat)}
	switch {
	case !hb.Enabled():
		fmt.Fprintln(out, "No heartbeat URL set ("+envBackupHeartbeat+"); nothing pinged.")
	case err != nil:
		if perr := hb.Fail(ctx); perr != nil {
			logging.New(errOut).Warn("heartbeat ping failed", "check", "backup", "err", perr)
		} else {
			fmt.Fprintln(out, "Told the backup heartbeat that this backup failed.")
		}
	default:
		if perr := hb.OK(ctx, time.Now()); perr != nil {
			logging.New(errOut).Warn("heartbeat ping failed", "check", "backup", "err", perr)
		} else {
			fmt.Fprintln(out, "Pinged the backup heartbeat.")
		}
	}
	return err
}

// makeBackup is one backup run. Any error, from reading the key on, is
// a failed backup.
func makeBackup(ctx context.Context, c config, out io.Writer) error {
	k, err := backup.ReadKey(c.KeyFile)
	if err != nil {
		return err
	}
	d, err := db.OpenMigrated(ctx, c.DB)
	if err != nil {
		return err
	}
	defer d.Close()
	set, err := settings.Load(ctx, d)
	if err != nil {
		return err
	}
	res, err := backup.Run(ctx, d, c.BackupDir, k, set.RecordsDays, time.Now())
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Backed up to %s (%d bytes, sha256 %s); deleted %d older than %d days.\n",
		res.File, res.Bytes, res.SHA256, res.Pruned, set.RecordsDays)
	return nil
}

// cmdRestore decrypts a backup into a new database and checks it
// (NFR-3). It never touches the live database.
func cmdRestore(ctx context.Context, c config, from, to string, args []string, out io.Writer) error {
	if from == "" || to == "" || len(args) != 0 {
		return errors.New("want -backup FILE and -to NEW.db")
	}
	k, err := backup.ReadKey(c.KeyFile)
	if err != nil {
		return err
	}
	r, err := backup.Restore(ctx, from, to, k)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Restored into %s: schema version %d, integrity check ok.\n", to, r.Version)
	for _, t := range backup.RestoreTables {
		if n, ok := r.Counts[t]; ok {
			fmt.Fprintf(out, "  %-12s %d rows\n", t, n)
		}
	}
	fmt.Fprintln(out, "To use it, stop Lineup, keep the old database aside, move this one into place, and start Lineup.")
	return nil
}
