package main

import (
	"bytes"
	"context"
	"encoding/base32"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/alert"
	"github.com/sfdeloach/lineup/internal/db"
	"github.com/sfdeloach/lineup/internal/flow"
	"github.com/sfdeloach/lineup/internal/keyfile"
	"github.com/sfdeloach/lineup/internal/lineup"
	"github.com/sfdeloach/lineup/internal/logging"
	"github.com/sfdeloach/lineup/internal/notice"
	"github.com/sfdeloach/lineup/internal/outbox"
	"github.com/sfdeloach/lineup/internal/scheduler"
	"github.com/sfdeloach/lineup/internal/settings"
	"github.com/sfdeloach/lineup/internal/totp"
	"github.com/sfdeloach/lineup/internal/web"
)

func cli(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	code := run(context.Background(), args, &out, &out)
	return code, out.String()
}

// teamASunday is the first Sunday of an odd month (Team A), at least 20
// days from now. The commands use the real clock, so a fixed date would
// pass its deadline one day: offers stop, and then links expire.
func teamASunday() string {
	now := time.Now().In(lineup.Zone)
	for m := 0; ; m++ {
		d := time.Date(now.Year(), now.Month()+time.Month(m), 1, 12, 0, 0, 0, lineup.Zone)
		d = d.AddDate(0, 0, (7-int(d.Weekday()))%7)
		if d.Month()%2 == 1 && d.After(now.AddDate(0, 0, 20)) {
			return d.Format(lineup.DateLayout)
		}
	}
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

// subject returns the messages whose subject starts with prefix.
func (r *recorder) subject(prefix string) []outbox.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ms []outbox.Message
	for _, m := range r.msgs {
		if strings.HasPrefix(m.Subject, prefix) {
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
	day := teamASunday()

	if code, out := cli(t, "seed", "-db", dbPath, "-file", seedFile); code != 0 {
		t.Fatalf("seed: %s", out)
	}
	code, out := cli(t, "generate", "-db", dbPath, day)
	if code != 0 {
		t.Fatalf("generate: %s", out)
	}
	for _, want := range []string{"service 1 at 09:30 (Team A): 20 positions, 0 open", "service 2 at 11:00 (Team A): 20 positions, 1 open"} {
		if !strings.Contains(out, want) {
			t.Errorf("generate output missing %q:\n%s", want, out)
		}
	}
	if code, out := cli(t, "publish", "-db", dbPath, day); code != 0 || !strings.Contains(out, "queued 39 emails") {
		t.Fatalf("publish: %d %s", code, out)
	}

	d, err := db.OpenMigrated(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer((&web.Server{TOTP: totp.NewBox(keyfile.Key{3}), DB: d, Log: quiet}).Handler())
	defer srv.Close()
	rec := &recorder{}
	w := &outbox.Worker{DB: d, Renderer: notice.Composer{BaseURL: srv.URL},
		Senders: map[string]outbox.Sender{outbox.Email: rec}, Log: quiet}

	if st, err := w.RunOnce(ctx); err != nil || st.Sent != 41+28+1 { // 39 men, 2 viewers (NOT-11), 28 standby invitations (STB-1), the fallback packet (NFR-13)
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
	// The administrator signs in (ACC-4, ACC-6): asks for a link, opens
	// it, taps the button, sets up his app and types its code.
	adminGet := signIn(t, srv.URL, w, rec, "admin.avery@example.org")
	_, admin := adminGet(srv.URL + "/admin")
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

	_, admin = adminGet(srv.URL + "/admin")
	for _, want := range []string{
		"1 confirmed, 19 unconfirmed, 0 open", // 1st service
		"0 confirmed, 18 unconfirmed, 2 open", // 2nd service: W10 vacant, L1 released
		"Sent <strong>71</strong>",            // and the sign-in link
	} {
		if !strings.Contains(admin, want) {
			t.Errorf("admin page missing %q", want)
		}
	}

	// The release confirmation goes out, with no action links, and the
	// position is offered to the on-duty deacons (CRC-3).
	if st, err := w.RunOnce(ctx); err != nil || st.Sent < 2 {
		t.Fatalf("deliver confirmation and offers: %+v %v", st, err)
	}
	if n := len(rec.subject("Open position: Lakeside 1, 2nd service")); n == 0 {
		t.Error("no offers of the released position")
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

var (
	signInRE = regexp.MustCompile(`http://[^\s]+/signin/[A-Za-z0-9_-]{43}`)
	secretRE = regexp.MustCompile(`<code>([A-Z2-7 ]+)</code>`)
	csrfRE   = regexp.MustCompile(`name="csrf" value="([^"]+)"`)
)

// signIn signs an administrator in through the pages, as a browser
// would, and returns a GET that uses his session.
func signIn(t *testing.T, base string, w *outbox.Worker, rec *recorder, email string) func(string) (int, string) {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	do := func(resp *http.Response, err error) (int, string) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := do(c.PostForm(base+"/signin", url.Values{"email": {email}})); code != 200 || !strings.Contains(body, "Check your email") {
		t.Fatalf("ask for a link: %d", code)
	}
	if st, err := w.RunOnce(context.Background()); err != nil || st.Sent != 1 {
		t.Fatalf("send the link: %+v %v", st, err)
	}
	ms := rec.to(email)
	link := signInRE.FindString(ms[len(ms)-1].Text)
	if link == "" {
		t.Fatalf("no sign-in link in:\n%s", ms[len(ms)-1].Text)
	}
	if code, body := do(c.Get(link)); code != 200 || !strings.Contains(body, "Sign in as") {
		t.Fatalf("open the link: %d", code)
	}
	code, body := do(c.PostForm(link, url.Values{}))
	m := secretRE.FindStringSubmatch(body)
	if code != 200 || m == nil {
		t.Fatalf("tap sign in: %d, no setup key", code)
	}
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ReplaceAll(m[1], " ", ""))
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"code": {totp.Code(secret, time.Now())}, "csrf": {csrfRE.FindStringSubmatch(body)[1]}}
	if code, body := do(c.PostForm(base+"/signin/enrol", form)); code != 200 || !strings.Contains(body, "Your recovery codes") {
		t.Fatalf("set up the app: %d", code)
	}
	return func(u string) (int, string) { return do(c.Get(u)) }
}

// rejecting fails every send to one address with a mail server's error
// that quotes it, as real ones do.
type rejecting struct {
	recorder
	addr string
}

func (r *rejecting) Send(ctx context.Context, m outbox.Message) (string, error) {
	if m.To.Address == r.addr {
		return "", fmt.Errorf("smtp: 550 5.1.1 <%s>: Recipient address rejected", m.To.Address)
	}
	return r.recorder.Send(ctx, m)
}

// Logs hold no addresses, numbers or tokens (ACC-7, REC-3): a sign-in,
// sends that succeed and one that fails quoting the address, a sweep
// that deletes, and a request that fails on a link's route, all through
// serve's logger.
func TestLogHygiene(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "lineup.db")
	seedFile, _ := filepath.Abs("../../testdata/seed.json")
	day := teamASunday()
	if code, out := cli(t, "seed", "-db", dbPath, "-file", seedFile); code != 0 {
		t.Fatalf("seed: %s", out)
	}
	if code, out := cli(t, "generate", "-db", dbPath, day); code != 0 {
		t.Fatalf("generate: %s", out)
	}
	if code, out := cli(t, "publish", "-db", dbPath, day); code != 0 {
		t.Fatalf("publish: %s", out)
	}
	d, err := db.OpenMigrated(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	buf := &syncBuffer{}
	log := logging.New(buf)
	srv := httptest.NewServer((&web.Server{TOTP: totp.NewBox(keyfile.Key{3}), DB: d, Log: log}).Handler())
	defer srv.Close()
	rec := &rejecting{addr: "elder.able@example.org"}
	w := &outbox.Worker{DB: d, Renderer: notice.Composer{BaseURL: srv.URL},
		Senders: map[string]outbox.Sender{outbox.Email: rec}, Log: log, MaxAttempts: 1}
	if st, err := w.RunOnce(ctx); err != nil || st.Failed != 2 || st.Sent == 0 {
		t.Fatalf("deliver: %+v %v", st, err)
	}
	// A real token, which must not reach the log either.
	ms := rec.to("deacon.baker@example.org")
	if len(ms) == 0 {
		t.Fatal("no email for Deacon Baker")
	}
	token := linkRE.FindString(ms[0].Text)
	if token == "" {
		t.Fatalf("no link in:\n%s", ms[0].Text)
	}
	token = token[len(token)-22:]
	if resp, err := http.Get(srv.URL + "/a/" + token); err == nil {
		resp.Body.Close()
	}
	signIn(t, srv.URL, w, &rec.recorder, "admin.avery@example.org")

	if _, err := d.Exec(`UPDATE services SET date = '2020-01-05'`); err != nil {
		t.Fatal(err)
	}
	if err := flow.Sweep(d, log)(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}

	d.Close() // every request now fails
	resp, err := http.Get(srv.URL + "/a/AbCdEfGhIjKlMnOpQrStUv")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("request on a closed database: status %d", resp.StatusCode)
	}

	out := buf.String()
	for _, want := range []string{"outbox: sent", "outbox: send failed", "signed in", `route="GET /a/{token}"`, `msg="sweep: records deleted" services=2`} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q", want)
		}
	}
	bad := []string{"@", "AbCdEfGh", "+1407", "555-01", "elder.able", "Elder Able", token}
	for _, b := range bad {
		if strings.Contains(out, b) {
			t.Errorf("log holds %q", b)
		}
	}
	if regexp.MustCompile(`\d{10}`).MatchString(out) {
		t.Error("log holds a long number")
	}
	if t.Failed() {
		t.Logf("log:\n%s", out)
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

// GEN-4, NOT-1, NOT-2, NOT-3, NOT-11, REC-1, NFR-7: with no one acting
// but one man confirming, two weeks of scheduler ticks publish, remind,
// freeze and summarize, sending each message exactly once.
func TestScheduledEndToEnd(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "lineup.db")
	seedFile, _ := filepath.Abs("../../testdata/seed.json")
	if code, out := cli(t, "seed", "-db", dbPath, "-file", seedFile); code != 0 {
		t.Fatalf("seed: %s", out)
	}
	if code, out := cli(t, "generate", "-db", dbPath, "2027-01-03"); code != 0 {
		t.Fatalf("generate: %s", out)
	}
	d, err := db.OpenMigrated(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	var mu sync.Mutex
	clock := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC) // day −12
	now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	quiet := slog.New(slog.DiscardHandler)
	srv := httptest.NewServer((&web.Server{TOTP: totp.NewBox(keyfile.Key{3}), DB: d, Now: now, Log: quiet}).Handler())
	defer srv.Close()
	rec := &recorder{}
	w := &outbox.Worker{DB: d, Renderer: notice.Composer{BaseURL: srv.URL, Now: now},
		Senders: map[string]outbox.Sender{outbox.Email: rec}, Hold: settings.Hold(d), Now: now, Log: quiet}
	s := &scheduler.Scheduler{DB: d, Runs: flow.Jobs(), Now: now, Log: quiet}

	confirmed := false
	for ; clock.Before(time.Date(2027, 1, 3, 18, 0, 0, 0, time.UTC)); clock = clock.Add(time.Hour) {
		if _, err := s.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := w.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		// Elder Able confirms the 1st service from his email.
		if able := rec.to("elder.able@example.org"); !confirmed && len(able) > 0 {
			confirm, _ := links(t, able[0])
			resp, err := http.PostForm(confirm, url.Values{})
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			confirmed = resp.StatusCode == 200
		}
	}
	if !confirmed {
		t.Fatal("couldn't confirm")
	}

	its, err := outbox.List(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, it := range its {
		if it.Status != outbox.Sent {
			t.Errorf("%s: %s %s", it.SendKey, it.Status, it.LastError)
		}
		kinds[it.Kind]++
	}
	want := map[string]int{
		notice.KindAssigned:  39, // every man assigned (NOT-1)
		notice.KindPublished: 2,  // each viewer, once for the day (NOT-11)
		notice.KindReminder:  38, // every man but Elder Able's 1st service (NOT-2)
		notice.KindSummary:   1,  // the one administrator (NOT-3)
		notice.KindFrozen:    2,  // each viewer (NOT-11)

		notice.KindStandbyInvite: 28, // each officer who could stand by (STB-1)
		notice.KindLeadLineup:    1,  // the day-of lead's final lineup (DAY-4)
		notice.KindPacket:        2,  // the fallback packet at publishing and freezing (NFR-13)
	}
	for k, n := range want {
		if kinds[k] != n {
			t.Errorf("%s: %d sent, want %d", k, kinds[k], n)
		}
	}
	if len(rec.msgs) != 82+28+3 {
		t.Errorf("%d messages delivered, want 113", len(rec.msgs))
	}
	seen := map[string]bool{}
	for _, m := range rec.msgs {
		k := m.To.Address + "|" + m.Subject
		if seen[k] {
			t.Errorf("sent twice: %s", k)
		}
		seen[k] = true
	}
	if as, _ := alert.Open(ctx, d); len(as) != 0 {
		t.Errorf("alerts on an on-time fortnight: %+v", as)
	}
	ss, _ := lineup.Services(ctx, d, "2027-01-03")
	for _, sv := range ss {
		if !sv.Frozen() {
			t.Errorf("service %d not frozen", sv.ServiceNo)
		}
	}
}

// NFR-8, NFR-10: jobs and alerts can be listed from the command line.
func TestCLIJobsAndAlerts(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "lineup.db")
	seedFile, _ := filepath.Abs("../../testdata/seed.json")
	cli(t, "seed", "-db", dbPath, "-file", seedFile)
	if code, out := cli(t, "jobs", "-db", dbPath); code != 0 || !strings.Contains(out, "No scheduled jobs") {
		t.Errorf("jobs, none: %d %q", code, out)
	}
	day := time.Now().In(lineup.Zone).AddDate(0, 0, 20).Format(lineup.DateLayout)
	cli(t, "generate", "-db", dbPath, day)
	code, out := cli(t, "jobs", "-db", dbPath)
	if code != 0 || strings.Count(out, "pending") != 6 || !strings.Contains(out, "9:00 am") || !strings.Contains(out, "5:00 pm") {
		t.Errorf("jobs: %d %q", code, out)
	}

	if code, out := cli(t, "alerts", "-db", dbPath); code != 0 || !strings.Contains(out, "No open alerts") {
		t.Errorf("alerts, none: %d %q", code, out)
	}
	d, _ := db.OpenMigrated(ctx, dbPath)
	alert.Raise(ctx, d, "k", alert.JobLate, "Sun Jan 3, 2027, morning service 1: the publish ran 2 hours late.", time.Now())
	d.Close()
	if code, out := cli(t, "alerts", "-db", dbPath); code != 0 || !strings.Contains(out, "1  ") || !strings.Contains(out, "ran 2 hours late") {
		t.Errorf("alerts: %d %q", code, out)
	}
	if code, out := cli(t, "alerts", "-db", dbPath, "ack", "1"); code != 0 || !strings.Contains(out, "marked seen") {
		t.Errorf("ack: %d %q", code, out)
	}
	if code, _ := cli(t, "alerts", "-db", dbPath, "ack", "1"); code != 1 {
		t.Error("second ack succeeded")
	}
	if code, _ := cli(t, "alerts", "-db", dbPath, "ack", "x"); code != 1 {
		t.Error("bad ID accepted")
	}
}

// CAL-8, NFR-9: settings and the pause switch are CLI commands for now.
func TestCLISettings(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "lineup.db")
	code, out := cli(t, "settings", "-db", dbPath)
	if code != 0 || !strings.Contains(out, "publish_days") || !strings.Contains(out, "(default)") {
		t.Fatalf("settings: %d %q", code, out)
	}
	if code, out := cli(t, "settings", "-db", dbPath, "set", "publish_days", "12"); code != 0 {
		t.Fatalf("set: %d %q", code, out)
	}
	if _, out := cli(t, "settings", "-db", dbPath); !regexp.MustCompile(`publish_days\s+12\s.*set .* by cli`).MatchString(out) {
		t.Errorf("after set: %q", out)
	}
	for _, args := range [][]string{
		{"settings", "-db", dbPath, "set", "publish_days", "soon"},
		{"settings", "-db", dbPath, "set", "nope", "1"},
		{"settings", "-db", dbPath, "frob"},
	} {
		if code, out := cli(t, args...); code != 1 {
			t.Errorf("lineup %v: %d %q", args, code, out)
		}
	}
	if code, out := cli(t, "pause", "-db", dbPath); code != 0 || !strings.Contains(out, "Paused") {
		t.Errorf("pause: %d %q", code, out)
	}
	if _, out := cli(t, "settings", "-db", dbPath); !regexp.MustCompile(`messages_paused\s+true`).MatchString(out) {
		t.Errorf("not paused: %q", out)
	}
	if code, out := cli(t, "resume", "-db", dbPath); code != 0 || !strings.Contains(out, "Resumed") {
		t.Errorf("resume: %d %q", code, out)
	}

	// ACC-8: the CLI's settings changes are in the audit log.
	code, out = cli(t, "audit", "-db", dbPath)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 3 ||
		!strings.Contains(lines[0], "cli       setting messages_paused: set (messages_paused: true → false)") ||
		!strings.Contains(lines[2], "setting publish_days: set (publish_days: 10 → 12)") {
		t.Errorf("audit: %d\n%s", code, out)
	}
}

// serve starts, answers, and shuts down cleanly when cancelled.
// withTOTPKey makes a TOTP key file and points serve at it.
func withTOTPKey(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "totp.key")
	if err := keyfile.Generate(path); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envTOTPKey, path)
	return path
}

func TestServeStartsAndStops(t *testing.T) {
	t.Setenv(envHeartbeat, "")
	t.Setenv(envSESTopic, "")
	t.Setenv(envSMTPUser, "")
	t.Setenv(envSMTPPassword, "")
	withTOTPKey(t)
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
	for _, want := range []string{"heartbeat off: LINEUP_HEARTBEAT_URL is not set", "bounce reports off: LINEUP_SES_TOPIC_ARN is not set",
		"smtp auth off", "lineup stopped"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("log lacks %q:\n%s", want, out.String())
		}
	}
}

// NOT-9: a topic that isn't an SNS topic ARN stops serve before it
// starts, without echoing the value.
func TestServeRefusesBadTopic(t *testing.T) {
	t.Setenv(envSESTopic, "arn:aws:s3:::not-a-topic-value")
	var out bytes.Buffer
	code := run(context.Background(), []string{"serve", "-db", filepath.Join(t.TempDir(), "lineup.db")}, &out, &out)
	if code == 0 || !strings.Contains(out.String(), "LINEUP_SES_TOPIC_ARN is not an SNS topic ARN") ||
		strings.Contains(out.String(), "not-a-topic-value") {
		t.Errorf("exit %d:\n%s", code, out.String())
	}
}

// NFR-10: serve pings the jobs heartbeat after a good tick, and never
// logs its URL.
func TestServePingsHeartbeat(t *testing.T) {
	p := &pings{}
	hb := httptest.NewServer(p)
	defer hb.Close()
	t.Setenv(envHeartbeat, hb.URL+pingPath)
	withTOTPKey(t)
	dbPath := filepath.Join(t.TempDir(), "lineup.db")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int)
	out := &syncBuffer{}
	go func() {
		done <- run(ctx, []string{"serve", "-db", dbPath, "-addr", "127.0.0.1:18090", "-smtp", "127.0.0.1:1"}, out, out)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for len(p.got()) == 0 {
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatalf("no heartbeat ping:\n%s", out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if code := <-done; code != 0 {
		t.Errorf("serve exit %d:\n%s", code, out.String())
	}
	if got := p.got(); len(got) != 1 || got[0] != pingPath {
		t.Errorf("pings %v, want one to %s", got, pingPath)
	}
	log := out.String()
	if !strings.Contains(log, "heartbeat on") || strings.Contains(log, "secret") || strings.Contains(log, "/ping/") {
		t.Errorf("log:\n%s", log)
	}
}

// syncBuffer is a bytes.Buffer safe for serve's goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// CAL-1, CAL-4: lineup calendar lists a year's dates as they stand,
// changing nothing.
func TestCalendarCommand(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "lineup.db")
	code, out := cli(t, "calendar", "-db", dbPath, "2027")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	for _, want := range []string{"Ligonier Sunday 2027: not entered", "2027-01-03  Sun  Communion Sunday morning",
		"2027-03-25  Thu  Maundy Thursday", "2027-12-19"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if n := strings.Count(out, "\n"); n != 27 { // Ligonier, header, 25 dates
		t.Errorf("%d lines, want 27", n)
	}
	if code, _ := cli(t, "calendar", "-db", dbPath, "next"); code == 0 {
		t.Error("a bad year was accepted")
	}
}

// ACC-6, NFR-5: the break-glass reset of an administrator's app.
func TestCLITOTPReset(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "lineup.db")
	seedFile, _ := filepath.Abs("../../testdata/seed.json")
	if code, out := cli(t, "seed", "-db", dbPath, "-file", seedFile); code != 0 {
		t.Fatalf("seed: %s", out)
	}
	d, err := db.OpenMigrated(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(`INSERT INTO totp (staff_id, sealed, created_at, confirmed_at)
		SELECT id, zeroblob(57), 'x', 'x' FROM staff WHERE name = 'Admin Avery'`); err != nil {
		t.Fatal(err)
	}
	code, out := cli(t, "totp", "-db", dbPath, "reset", "ADMIN.AVERY@example.org")
	if code != 0 || !strings.Contains(out, "Removed Admin Avery's authenticator app") {
		t.Fatalf("reset: %d %s", code, out)
	}
	var n int
	d.QueryRow(`SELECT count(*) FROM totp`).Scan(&n)
	if n != 0 {
		t.Error("app not removed")
	}
	if code, out := cli(t, "audit", "-db", dbPath); code != 0 || !strings.Contains(out, "totp-reset") {
		t.Errorf("audit: %s", out)
	}
	if code, out := cli(t, "totp", "-db", dbPath, "reset", "nobody@example.org"); code != 1 || !strings.Contains(out, "nobody in Lineup") {
		t.Errorf("unknown: %d %s", code, out)
	}
	if code, out := cli(t, "totp", "-db", dbPath); code != 1 || !strings.Contains(out, "want: reset EMAIL") {
		t.Errorf("no args: %d %s", code, out)
	}
}

// NFR-3: keygen once, back up, restore into a new file; restore refuses
// an existing file, and backup refuses a missing key.
func TestCLIBackupRestore(t *testing.T) {
	t.Setenv("LINEUP_BACKUP_KEY_FILE", "")
	t.Setenv("LINEUP_BACKUP_DIR", "")
	t.Setenv(envBackupHeartbeat, "")
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "lineup.db")
	keyPath := filepath.Join(dir, "backup.key")
	backups := filepath.Join(dir, "backups")
	seedFile, _ := filepath.Abs("../../testdata/seed.json")
	if code, out := cli(t, "seed", "-db", dbPath, "-file", seedFile); code != 0 {
		t.Fatalf("seed: %d %q", code, out)
	}

	if code, out := cli(t, "backup", "-db", dbPath, "-dir", backups); code != 1 || !strings.Contains(out, "no key file given") {
		t.Errorf("backup without a key: %d %q", code, out)
	}
	if code, out := cli(t, "backup", "keygen", "-key", keyPath); code != 0 || !strings.Contains(out, "break-glass envelope") {
		t.Fatalf("keygen: %d %q", code, out)
	}
	if code, _ := cli(t, "backup", "keygen", "-key", keyPath); code != 1 {
		t.Error("keygen replaced the key")
	}
	code, out := cli(t, "backup", "-db", dbPath, "-dir", backups, "-key", keyPath)
	if code != 0 || !strings.Contains(out, "Backed up to lineup-") || !strings.Contains(out, "older than 30 days") {
		t.Fatalf("backup: %d %q", code, out)
	}
	if !strings.Contains(out, "nothing pinged") {
		t.Errorf("backup with no heartbeat URL doesn't say so: %q", out)
	}
	es, _ := os.ReadDir(backups)
	if len(es) != 1 {
		t.Fatalf("backup directory holds %d files", len(es))
	}
	file := filepath.Join(backups, es[0].Name())

	to := filepath.Join(dir, "restored.db")
	code, out = cli(t, "restore", "-key", keyPath, "-backup", file, "-to", to)
	if code != 0 || !strings.Contains(out, "integrity check ok") || !regexp.MustCompile(`officers\s+\d+ rows`).MatchString(out) {
		t.Fatalf("restore: %d %q", code, out)
	}
	if code, out := cli(t, "restore", "-key", keyPath, "-backup", file, "-to", to); code != 1 || !strings.Contains(out, "exists") {
		t.Errorf("restore over a file: %d %q", code, out)
	}
	if code, out := cli(t, "restore", "-key", keyPath, "-backup", file); code != 1 || !strings.Contains(out, "want -backup") {
		t.Errorf("restore without -to: %d %q", code, out)
	}
	if _, out := cli(t, "help"); !strings.Contains(out, "LINEUP_BACKUP_KEY_FILE") || !strings.Contains(out, "restore") {
		t.Error("usage doesn't describe backups")
	}
}

// pings is a stand-in for the outside heartbeat service (NFR-10).
type pings struct {
	mu    sync.Mutex
	paths []string
}

func (p *pings) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.paths = append(p.paths, r.URL.Path)
	p.mu.Unlock()
}

func (p *pings) got() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.paths...)
}

// The secret part of the test ping URLs, which must never be printed.
const pingPath = "/ping/7c1d-secret"

// NFR-10: lineup backup pings its heartbeat when done and /fail when it
// fails; a ping that fails changes nothing but a warning, and never
// prints the URL.
func TestCLIBackupHeartbeat(t *testing.T) {
	t.Setenv("LINEUP_BACKUP_DIR", "")
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "lineup.db")
	keyPath := filepath.Join(dir, "backup.key")
	t.Setenv("LINEUP_BACKUP_KEY_FILE", keyPath)
	backups := filepath.Join(dir, "backups")
	if code, out := cli(t, "backup", "keygen"); code != 0 {
		t.Fatalf("keygen: %d %q", code, out)
	}
	p := &pings{}
	srv := httptest.NewServer(p)
	defer srv.Close()
	t.Setenv(envBackupHeartbeat, srv.URL+pingPath)

	code, out := cli(t, "backup", "-db", dbPath, "-dir", backups)
	if code != 0 || !strings.Contains(out, "Pinged the backup heartbeat.") {
		t.Fatalf("backup: %d %q", code, out)
	}
	if got := p.got(); len(got) != 1 || got[0] != pingPath {
		t.Errorf("pings after a good backup: %v", got)
	}

	// A failed backup (the backup directory is a file) pings /fail and
	// keeps its exit status and error.
	notDir := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out = cli(t, "backup", "-db", dbPath, "-dir", notDir)
	if code != 1 || !strings.Contains(out, "lineup backup:") || !strings.Contains(out, "backup failed") {
		t.Errorf("failed backup: %d %q", code, out)
	}
	// So does a backup that can't even read its key.
	if code, _ := cli(t, "backup", "-db", dbPath, "-dir", backups, "-key", filepath.Join(dir, "missing.key")); code != 1 {
		t.Errorf("backup with a missing key: exit %d", code)
	}
	if got := p.got(); len(got) != 3 || got[1] != pingPath+"/fail" || got[2] != pingPath+"/fail" {
		t.Errorf("pings after failed backups: %v", got)
	}

	// The service is down: the backup still succeeds, with a warning
	// that doesn't hold the URL.
	srv.Close()
	code, out = cli(t, "backup", "-db", dbPath, "-dir", filepath.Join(dir, "backups2")) // not the same second's name
	if code != 0 || !strings.Contains(out, "Backed up to") || !strings.Contains(out, "heartbeat ping failed") {
		t.Errorf("backup with the heartbeat down: %d %q", code, out)
	}
	if strings.Contains(out, "secret") || strings.Contains(out, "/ping/") {
		t.Errorf("output holds the ping URL: %q", out)
	}
	d, err := db.OpenMigrated(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var ok, failed int
	if err := d.QueryRow(`SELECT count(*) FILTER (WHERE status = 'ok'), count(*) FILTER (WHERE status <> 'ok') FROM backups`).Scan(&ok, &failed); err != nil {
		t.Fatal(err)
	}
	if ok != 2 || failed != 1 {
		t.Errorf("backups table: %d ok, %d failed; want 2 and 1", ok, failed)
	}
}
