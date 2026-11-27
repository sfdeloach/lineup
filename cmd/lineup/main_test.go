package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/db"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/web"
)

func cli(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	code := run(context.Background(), args, &out, &out)
	return code, out.String()
}

type recorder struct {
	mu   sync.Mutex
	msgs []outbox.Message
}

func (r *recorder) Send(_ context.Context, m outbox.Message) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, m)
	return "<e2e@example.org>", nil
}

func (r *recorder) to(addr string) []outbox.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ms []outbox.Message
	for _, m := range r.msgs {
		if m.To.Address == addr {
			ms = append(ms, m)
		}
	}
	return ms
}

var linkRE = regexp.MustCompile(`https?://[^\s"]+/a/[A-Za-z0-9_-]{22}`)

// links returns a message's confirm and release links, in that order.
func links(t *testing.T, m outbox.Message) (confirm, release string) {
	t.Helper()
	ls := linkRE.FindAllString(m.Text, -1)
	if len(ls) != 2 {
		t.Fatalf("message %q has %d action links, want 2", m.Subject, len(ls))
	}
	return ls[0], ls[1]
}

// End to end, steps 1–10: seed → generate → publish → deliver → open a
// link (no change) → confirm and release by POST → admin page → release
// confirmation delivered.
func TestEndToEnd(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "lineup.db")
	seedFile, _ := filepath.Abs("../../testdata/seed.json")

	if code, out := cli(t, "seed", "-db", dbPath, "-file", seedFile); code != 0 {
		t.Fatalf("seed: %s", out)
	}
	code, out := cli(t, "generate", "-db", dbPath, "2027-01-03")
	if code != 0 {
		t.Fatalf("generate: %s", out)
	}
	for _, want := range []string{"service 1 at 09:30 (Team A): 20 positions, 0 open", "service 2 at 11:00 (Team A): 20 positions, 1 open"} {
		if !strings.Contains(out, want) {
			t.Errorf("generate output missing %q:\n%s", want, out)
		}
	}
	if code, out := cli(t, "publish", "-db", dbPath, "2027-01-03"); code != 0 || !strings.Contains(out, "queued 39 emails") {
		t.Fatalf("publish: %d %s", code, out)
	}

	d, err := db.OpenMigrated(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer((&web.Server{DB: d, Log: quiet}).Handler())
	defer srv.Close()
	rec := &recorder{}
	w := &outbox.Worker{DB: d, Renderer: notice.Composer{BaseURL: srv.URL},
		Senders: map[string]outbox.Sender{outbox.Email: rec}, Log: quiet}

	if st, err := w.RunOnce(ctx); err != nil || st.Sent != 39 {
		t.Fatalf("deliver: %+v %v", st, err)
	}

	// Elder Able serves L1 at both services: two emails, two sets of links.
	able := rec.to("elder.able@example.org")
	if len(able) != 2 {
		t.Fatalf("Elder Able got %d emails, want 2", len(able))
	}
	confirm1, _ := links(t, able[0])
	_, release2 := links(t, able[1])

	get := func(u string) (int, string) {
		resp, err := http.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	post := func(u string) (int, string) {
		resp, err := http.PostForm(u, url.Values{})
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	// Opening a link, as an email scanner would, changes nothing (ACC-5).
	for i := 0; i < 3; i++ {
		if code, body := get(confirm1); code != 200 || !strings.Contains(body, "Confirm: I will serve") {
			t.Fatalf("GET confirm: %d", code)
		}
	}
	_, admin := get(srv.URL + "/admin")
	if !strings.Contains(admin, "0 confirmed, 20 unconfirmed, 0 open") {
		t.Fatal("opening a link changed the lineup")
	}

	// Confirm the 1st service; release the 2nd.
	if code, body := post(confirm1); code != 200 || !strings.Contains(body, "confirmed") {
		t.Fatalf("POST confirm: %d", code)
	}
	if code, body := post(release2); code != 200 || !strings.Contains(body, "Position released") {
		t.Fatalf("POST release: %d", code)
	}
	if _, body := post(confirm1); !strings.Contains(body, "Already done") {
		t.Error("replayed confirm did not say already done")
	}

	_, admin = get(srv.URL + "/admin")
	for _, want := range []string{
		"1 confirmed, 19 unconfirmed, 0 open", // 1st service
		"0 confirmed, 18 unconfirmed, 2 open", // 2nd service: W10 vacant, L1 released
		"Sent <strong>39</strong>", "Queued <strong>1</strong>",
	} {
		if !strings.Contains(admin, want) {
			t.Errorf("admin page missing %q", want)
		}
	}

	// The release confirmation goes out, with no action links.
	if st, err := w.RunOnce(ctx); err != nil || st.Sent != 1 {
		t.Fatalf("deliver confirmation: %+v %v", st, err)
	}
	able = rec.to("elder.able@example.org")
	last := able[len(able)-1]
	if !strings.HasPrefix(last.Subject, "Released: Lakeside 1, 2nd service") || linkRE.MatchString(last.Text) {
		t.Errorf("confirmation %q:\n%s", last.Subject, last.Text)
	}
	if st, _ := w.RunOnce(ctx); st != (outbox.Stats{}) {
		t.Errorf("extra deliveries: %+v", st)
	}
}

func TestCLIErrors(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "lineup.db")
	seedFile, _ := filepath.Abs("../../testdata/seed.json")
	cases := []struct {
		args []string
		code int
		want string
	}{
		{nil, 2, "usage"},
		{[]string{"frobnicate"}, 2, "unknown command"},
		{[]string{"generate", "-db", dbPath}, 1, "want one date"},
		{[]string{"generate", "-db", dbPath, "01/03/2027"}, 1, "YYYY-MM-DD"},
		{[]string{"publish", "-db", dbPath, "2027-01-03"}, 1, "no services"},
		{[]string{"seed", "-db", dbPath, "-file", "/nonexistent/seed.json"}, 1, "no such file"},
	}
	for _, c := range cases {
		code, out := cli(t, c.args...)
		if code != c.code || !strings.Contains(out, c.want) {
			t.Errorf("lineup %v: exit %d, output %q; want %d containing %q", c.args, code, out, c.code, c.want)
		}
	}

	cli(t, "seed", "-db", dbPath, "-file", seedFile)
	if code, out := cli(t, "seed", "-db", dbPath, "-file", seedFile); code != 1 || !strings.Contains(out, "already has officers") {
		t.Errorf("second seed: %d %q", code, out)
	}
	cli(t, "generate", "-db", dbPath, "2027-01-03")
	if code, out := cli(t, "generate", "-db", dbPath, "2027-01-03"); code != 1 || !strings.Contains(out, "already exists") {
		t.Errorf("second generate: %d %q", code, out)
	}
}

// serve starts, answers, and shuts down cleanly when cancelled.
func TestServeStartsAndStops(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "lineup.db")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int)
	var out bytes.Buffer
	go func() {
		done <- run(ctx, []string{"serve", "-db", dbPath, "-addr", "127.0.0.1:18089", "-smtp", "127.0.0.1:1"}, &out, &out)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get("http://127.0.0.1:18089/guide/L1")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Errorf("guide: status %d", resp.StatusCode)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve did not start: %v\n%s", err, out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("serve exit %d:\n%s", code, out.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not stop")
	}
}
