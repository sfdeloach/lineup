package bounce

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Envelope is a message SNS posts to an HTTPS subscriber.
type Envelope struct {
	Type             string
	MessageId        string
	Token            string
	TopicArn         string
	Subject          string
	Message          string
	Timestamp        string
	SignatureVersion string
	Signature        string
	SigningCertURL   string `json:"SigningCertURL"`
	SubscribeURL     string `json:"SubscribeURL"`
}

// Types of SNS message.
const (
	Notification             = "Notification"
	SubscriptionConfirmation = "SubscriptionConfirmation"
	UnsubscribeConfirmation  = "UnsubscribeConfirmation"
)

// Rejected says why a post was refused, in a word fit for the log: it
// never holds the post's contents.
type Rejected struct{ Reason string }

func (r *Rejected) Error() string { return "sns: rejected: " + r.Reason }

func reject(reason string) error { return &Rejected{reason} }

// MaxAge is how far a message's timestamp may be from now. SNS retries a
// failed post for at most an hour (set in the runbook), so anything
// older is a replay.
const MaxAge = time.Hour

// snsHost is the only kind of host a signing certificate or
// subscription link may be on.
var snsHost = regexp.MustCompile(`^sns\.([a-z0-9-]+)\.amazonaws\.com$`)

// Verifier checks that a post came from SNS, for one topic (NOT-9).
type Verifier struct {
	TopicARN string           // the only topic accepted
	Client   *http.Client     // fetches certificates and confirms; defaults to a 10 s client
	Roots    *x509.CertPool   // trusted roots; nil means the system's
	Now      func() time.Time // defaults to time.Now

	mu    sync.Mutex
	certs map[string]*x509.Certificate // verified signing certificates, by URL
}

func (v *Verifier) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

func (v *Verifier) client() *http.Client {
	if v.Client != nil {
		return v.Client
	}
	return &http.Client{Timeout: 10 * time.Second}
}

// region is the region of an SNS topic ARN (arn:aws:sns:REGION:...).
func region(arn string) string {
	parts := strings.Split(arn, ":")
	if len(parts) < 6 || parts[0] != "arn" || parts[2] != "sns" {
		return ""
	}
	return parts[3]
}

// ValidTopic reports whether arn looks like an SNS topic ARN.
func ValidTopic(arn string) bool {
	return region(arn) != "" && len(strings.Split(arn, ":")) == 6
}

// snsURL checks that s is an https link to SNS in this region, with no
// user, port or trickery in the host.
func snsURL(s, wantRegion string) (*url.URL, bool) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Opaque != "" {
		return nil, false
	}
	m := snsHost.FindStringSubmatch(u.Host)
	if m == nil || m[1] != wantRegion {
		return nil, false
	}
	return u, true
}

// Verify checks a post: the configured topic, signature version 2, a
// signing certificate fetched from SNS's own host in the topic's region
// and chaining to a trusted root, the signature over SNS's canonical
// form, and a timestamp within MaxAge. It returns a *Rejected, or
// another error when the certificate couldn't be fetched.
func (v *Verifier) Verify(ctx context.Context, e Envelope) error {
	rg := region(v.TopicARN)
	if rg == "" {
		return errors.New("sns: no topic configured")
	}
	if e.TopicArn != v.TopicARN {
		return reject("topic")
	}
	if e.Type != Notification && e.Type != SubscriptionConfirmation && e.Type != UnsubscribeConfirmation {
		return reject("type")
	}
	if e.SignatureVersion != "2" {
		return reject("signature-version")
	}
	u, ok := snsURL(e.SigningCertURL, rg)
	if !ok || !strings.HasSuffix(u.Path, ".pem") {
		return reject("cert-url")
	}
	ts, err := time.Parse(time.RFC3339, e.Timestamp)
	if err != nil {
		return reject("timestamp")
	}
	if d := v.now().Sub(ts); d > MaxAge || d < -MaxAge {
		return reject("stale")
	}
	sig, err := base64.StdEncoding.DecodeString(e.Signature)
	if err != nil {
		return reject("signature")
	}
	cert, err := v.cert(ctx, u)
	if err != nil {
		return err
	}
	pub, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok {
		return reject("cert")
	}
	sum := sha256.Sum256([]byte(canonical(e)))
	if rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig) != nil {
		return reject("signature")
	}
	return nil
}

// canonical is the string SNS signs: chosen fields as name and value
// lines, in this order.
func canonical(e Envelope) string {
	var b strings.Builder
	add := func(k, v string) {
		b.WriteString(k)
		b.WriteByte('\n')
		b.WriteString(v)
		b.WriteByte('\n')
	}
	add("Message", e.Message)
	add("MessageId", e.MessageId)
	if e.Type == Notification {
		if e.Subject != "" {
			add("Subject", e.Subject)
		}
		add("Timestamp", e.Timestamp)
	} else {
		add("SubscribeURL", e.SubscribeURL)
		add("Timestamp", e.Timestamp)
		add("Token", e.Token)
	}
	add("TopicArn", e.TopicArn)
	add("Type", e.Type)
	return b.String()
}

// cert fetches, checks and caches the signing certificate at u.
func (v *Verifier) cert(ctx context.Context, u *url.URL) (*x509.Certificate, error) {
	key := u.String()
	v.mu.Lock()
	c := v.certs[key]
	v.mu.Unlock()
	if c != nil && v.now().Before(c.NotAfter) {
		return c, nil
	}
	body, err := v.get(ctx, key, 64<<10)
	if err != nil {
		return nil, fmt.Errorf("sns: fetching the signing certificate: %w", err)
	}
	var chain []*x509.Certificate
	for rest := body; ; {
		var blk *pem.Block
		blk, rest = pem.Decode(rest)
		if blk == nil {
			break
		}
		if blk.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(blk.Bytes)
		if err != nil {
			return nil, reject("cert")
		}
		chain = append(chain, c)
	}
	if len(chain) == 0 {
		return nil, reject("cert")
	}
	inter := x509.NewCertPool()
	for _, c := range chain[1:] {
		inter.AddCert(c)
	}
	if _, err := chain[0].Verify(x509.VerifyOptions{
		DNSName: u.Hostname(), Roots: v.Roots, Intermediates: inter, CurrentTime: v.now(),
	}); err != nil {
		return nil, reject("cert")
	}
	v.mu.Lock()
	if v.certs == nil || len(v.certs) >= 16 {
		v.certs = map[string]*x509.Certificate{}
	}
	v.certs[key] = chain[0]
	v.mu.Unlock()
	return chain[0], nil
}

// Confirm accepts a verified subscription confirmation by opening its
// SubscribeURL, which must be on SNS's host in the topic's region.
func (v *Verifier) Confirm(ctx context.Context, e Envelope) error {
	if e.Type != SubscriptionConfirmation {
		return reject("type")
	}
	if _, ok := snsURL(e.SubscribeURL, region(v.TopicARN)); !ok {
		return reject("subscribe-url")
	}
	if _, err := v.get(ctx, e.SubscribeURL, 64<<10); err != nil {
		return fmt.Errorf("sns: confirming the subscription: %w", err)
	}
	return nil
}

// get fetches an https URL, at most max bytes, following no redirect.
// Its errors never hold
// the URL, which for a subscription carries a token.
func (v *Verifier) get(ctx context.Context, u string, max int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, errors.New("bad URL")
	}
	c := *v.client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, errors.New("too large")
	}
	return b, nil
}
