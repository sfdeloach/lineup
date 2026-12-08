package heartbeat_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/heartbeat"
)

// The secret part of a ping URL, which must never show in an error.
const secret = "/ping/0f8e2c1a-secret-check"

type stand struct {
	mu     sync.Mutex
	paths  []string
	status int
}

func (s *stand) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paths = append(s.paths, r.Method+" "+r.URL.Path)
	if s.status != 0 {
		w.WriteHeader(s.status)
	}
}

func (s *stand) got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...)
}

func newStand(t *testing.T) (*stand, string) {
	s := &stand{}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return s, srv.URL + secret
}

func TestOKThrottles(t *testing.T) {
	s, u := newStand(t)
	p := &heartbeat.Pinger{URL: u, Every: 5 * time.Minute}
	ctx := context.Background()
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	// A one-minute ticker drifts: the fifth tick can come a moment
	// before five minutes are up, and still pings.
	for _, at := range []time.Duration{0, time.Minute, 4*time.Minute + 40*time.Second, 5*time.Minute - 3*time.Millisecond, 6 * time.Minute, 9*time.Minute + 30*time.Second, 10 * time.Minute} {
		if err := p.OK(ctx, t0.Add(at)); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"GET " + secret, "GET " + secret, "GET " + secret} // at 0, about 5 and 10 minutes
	if got := s.got(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("pings %v, want %v", got, want)
	}
}

func TestFailedOKIsRetriedNextTime(t *testing.T) {
	s, u := newStand(t)
	s.status = http.StatusServiceUnavailable
	p := &heartbeat.Pinger{URL: u, Every: 5 * time.Minute}
	ctx := context.Background()
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	err := p.OK(ctx, t0)
	if err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("err = %v, want a 503", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("error holds the URL: %v", err)
	}
	s.mu.Lock()
	s.status = 0
	s.mu.Unlock()
	if err := p.OK(ctx, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if n := len(s.got()); n != 2 {
		t.Errorf("%d pings, want 2 (the failed one tried again)", n)
	}
}

func TestFail(t *testing.T) {
	s, u := newStand(t)
	p := &heartbeat.Pinger{URL: u + "/"}
	if err := p.Fail(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := s.got(); len(got) != 1 || got[0] != "GET "+secret+"/fail" {
		t.Errorf("pings %v, want GET %s/fail", got, secret)
	}
}

func TestOffDoesNothing(t *testing.T) {
	var p heartbeat.Pinger
	if p.Enabled() {
		t.Error("enabled with no URL")
	}
	if err := p.OK(context.Background(), time.Now()); err != nil {
		t.Error(err)
	}
	if err := p.Fail(context.Background()); err != nil {
		t.Error(err)
	}
	var nilp *heartbeat.Pinger
	if nilp.Enabled() || nilp.OK(context.Background(), time.Now()) != nil {
		t.Error("a nil Pinger should be off")
	}
}

func TestErrorsNeverHoldTheURL(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	u := srv.URL + secret
	srv.Close() // nothing listens now
	p := &heartbeat.Pinger{URL: u}
	for name, err := range map[string]error{
		"OK":   p.OK(context.Background(), time.Now()),
		"Fail": p.Fail(context.Background()),
	} {
		if err == nil {
			t.Fatalf("%s: no error from a closed server", name)
		}
		if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "/ping/") {
			t.Errorf("%s: error holds the URL: %v", name, err)
		}
	}
	bad := &heartbeat.Pinger{URL: "http://exa mple.org" + secret}
	if err := bad.OK(context.Background(), time.Now()); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("bad URL: err = %v", err)
	}
}

func TestTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	p := &heartbeat.Pinger{URL: srv.URL + secret, Client: &http.Client{Timeout: 50 * time.Millisecond}}
	start := time.Now()
	err := p.OK(context.Background(), start)
	if err == nil {
		t.Fatal("no error from a server that never answers")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("error holds the URL: %v", err)
	}
}
