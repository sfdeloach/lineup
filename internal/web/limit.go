package web

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// limiter counts requests per client IP address in fixed windows, in
// memory: at most max in each window (ACC-4: asking for sign-in links).
// Lineup runs as one process, so memory is enough; a restart forgets.
type limiter struct {
	max    int
	window time.Duration

	mu   sync.Mutex
	seen map[string]*bucket
}

type bucket struct {
	start time.Time
	n     int
}

func newLimiter(max int, window time.Duration) *limiter {
	return &limiter{max: max, window: window, seen: map[string]*bucket{}}
}

// allow counts a request from ip at now and reports whether it is
// within the limit.
func (l *limiter) allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.seen) > 10000 { // forget finished windows now and then
		for k, b := range l.seen {
			if now.Sub(b.start) >= l.window {
				delete(l.seen, k)
			}
		}
	}
	b := l.seen[ip]
	if b == nil || now.Sub(b.start) >= l.window {
		b = &bucket{start: now}
		l.seen[ip] = b
	}
	b.n++
	return b.n <= l.max
}

// clientIP is the address a request came from. Behind Caddy every
// request comes from the proxy, so when RemoteAddr is TrustedProxy the
// address Caddy added last to X-Forwarded-For is used instead. That
// entry is the one Caddy saw; anything before it was sent by the client
// and could be made up.
func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if s.TrustedProxy == "" || host != s.TrustedProxy {
		return host
	}
	xff := r.Header.Values("X-Forwarded-For")
	if len(xff) == 0 {
		return host
	}
	hops := strings.Split(xff[len(xff)-1], ",")
	if ip := net.ParseIP(strings.TrimSpace(hops[len(hops)-1])); ip != nil {
		return ip.String()
	}
	return host
}
