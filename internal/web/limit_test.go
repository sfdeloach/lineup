package web

import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestLimiter(t *testing.T) {
	l := newLimiter(3, time.Minute)
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	for i := 1; i <= 4; i++ {
		if got := l.allow("192.0.2.1", at); got != (i <= 3) {
			t.Errorf("request %d: %v", i, got)
		}
	}
	if !l.allow("192.0.2.2", at) {
		t.Error("another address limited")
	}
	if !l.allow("192.0.2.1", at.Add(time.Minute)) {
		t.Error("not allowed in the next window")
	}
}

// Behind Caddy the client is the last X-Forwarded-For hop, and only
// when the request comes from the trusted proxy.
func TestClientIP(t *testing.T) {
	s := &Server{TrustedProxy: "127.0.0.1"}
	r := httptest.NewRequest("POST", "/signin", nil)
	r.RemoteAddr = "127.0.0.1:5000"
	r.Header.Add("X-Forwarded-For", "203.0.113.9, 198.51.100.4")
	if got := s.clientIP(r); got != "198.51.100.4" {
		t.Errorf("behind the proxy: %s", got)
	}
	r.RemoteAddr = "192.0.2.5:5000" // not the proxy: its header is ignored
	if got := s.clientIP(r); got != "192.0.2.5" {
		t.Errorf("not from the proxy: %s", got)
	}
	if got := (&Server{}).clientIP(r); got != "192.0.2.5" {
		t.Errorf("no proxy trusted: %s", got)
	}
	r.RemoteAddr = "127.0.0.1:5000"
	r.Header.Set("X-Forwarded-For", "junk")
	if got := s.clientIP(r); got != "127.0.0.1" {
		t.Errorf("junk header: %s", got)
	}
}
