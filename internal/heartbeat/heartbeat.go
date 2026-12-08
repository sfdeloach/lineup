// Package heartbeat pings an outside check, such as healthchecks.io, so
// the administrator hears when Lineup's scheduled jobs or its nightly
// backup stop running at all (NFR-10). The in-app alerts cover a job
// that ran badly; only something outside can notice that nothing ran.
//
// A ping URL is a secret: anyone holding it can fake a heartbeat. It
// comes from the environment, never from the repository or a flag, and
// it never appears in a log line or an error (NFR-14).
//
// A ping that fails never changes what the job or the backup did: the
// caller logs it and carries on. If pings stop, the outside check
// raises the alarm after its grace period.
package heartbeat

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Timeout bounds one ping.
const Timeout = 10 * time.Second

// Pinger pings one check. The zero value, with no URL, does nothing.
type Pinger struct {
	URL    string        // the check's ping URL; empty turns pinging off
	Every  time.Duration // OK pings at most this often; 0 pings every time
	Client *http.Client  // defaults to a client with Timeout

	mu   sync.Mutex
	last time.Time // the last OK ping that succeeded
}

// Enabled says whether a URL is set.
func (p *Pinger) Enabled() bool { return p != nil && p.URL != "" }

// OK says all is well. It pings about once per Every: the wait starts
// from the last ping that succeeded, so a failed one is tried again the
// next time OK is called. It returns nil when off or not yet due.
//
// A twentieth of Every is allowed early, so a caller on a one-minute
// ticker, whose ticks drift by milliseconds, pings on the fifth tick of
// five minutes rather than the sixth.
func (p *Pinger) OK(ctx context.Context, now time.Time) error {
	if !p.Enabled() {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.last.IsZero() && now.Sub(p.last) < p.Every-p.Every/20 {
		return nil
	}
	if err := p.ping(ctx, p.URL); err != nil {
		return err
	}
	p.last = now
	return nil
}

// Fail says the run failed, so the check alerts at once rather than
// after its grace period (healthchecks.io's /fail endpoint).
func (p *Pinger) Fail(ctx context.Context) error {
	if !p.Enabled() {
		return nil
	}
	return p.ping(ctx, strings.TrimRight(p.URL, "/")+"/fail")
}

// ping sends one GET. Its error never holds the URL.
func (p *Pinger) ping(ctx context.Context, u string) error {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return errors.New("heartbeat: the ping URL is not valid")
	}
	c := p.Client
	if c == nil {
		c = &http.Client{Timeout: Timeout}
	}
	resp, err := c.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err // drop the URL
		}
		return fmt.Errorf("heartbeat: ping failed: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("heartbeat: ping answered %s", resp.Status)
	}
	return nil
}
