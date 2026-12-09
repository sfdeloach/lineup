// Package snstest stands in for Amazon SNS in tests: a certificate
// authority, a signing certificate served from an https
// sns.<region>.amazonaws.com host (really a local server), and a signer
// for messages. Nothing reaches AWS.
package snstest

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/bounce"
)

// Topic is an invented topic ARN (account 000000000000 doesn't exist).
const Topic = "arn:aws:sns:us-east-1:000000000000:lineup-test"

// Host is SNS's host for Topic's region.
const Host = "sns.us-east-1.amazonaws.com"

// SNS is a fake SNS host with its own certificate authority.
type SNS struct {
	Server *httptest.Server
	Roots  *x509.CertPool // trusts the fake authority only
	key    *rsa.PrivateKey

	mu        sync.Mutex
	Requested []string // paths and queries fetched, in order
}

// New starts a fake SNS host, stopped when the test ends.
func New(t testing.TB) *SNS {
	t.Helper()
	caKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	// Valid for years, so tests at fixed dates pass.
	from, until := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2040, 1, 1, 0, 0, 0, 0, time.UTC)
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Lineup Test CA"},
		NotBefore: from, NotAfter: until,
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: Host}, DNSNames: []string{Host},
		NotBefore: from, NotAfter: until,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leafPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})

	s := &SNS{Roots: x509.NewCertPool(), key: key}
	s.Roots.AddCert(ca)
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.Requested = append(s.Requested, r.URL.RequestURI())
		s.mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, ".pem"):
			w.Write(leafPEM)
		case r.URL.Query().Get("Action") == "ConfirmSubscription":
			w.Write([]byte("<ConfirmSubscriptionResponse/>"))
		default:
			http.NotFound(w, r)
		}
	}))
	s.Server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: key}}}
	s.Server.StartTLS()
	t.Cleanup(s.Server.Close)
	return s
}

// Client reaches the fake host whatever address is asked for, and
// trusts only the fake authority.
func (s *SNS) Client() *http.Client {
	addr := s.Server.Listener.Addr().String()
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
		TLSClientConfig: &tls.Config{RootCAs: s.Roots},
	}}
}

// Paths returns what was fetched so far.
func (s *SNS) Paths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.Requested...)
}

// CertURL is where the signing certificate is served.
const CertURL = "https://" + Host + "/SimpleNotificationService-test.pem"

// Notification is a signed SNS notification carrying msg.
func (s *SNS) Notification(msg string, at time.Time) bounce.Envelope {
	e := bounce.Envelope{
		Type: bounce.Notification, MessageId: "11111111-2222-3333-4444-" + at.Format("150405000000"),
		TopicArn: Topic, Message: msg, Timestamp: at.UTC().Format("2006-01-02T15:04:05.000Z"),
	}
	s.Sign(&e)
	return e
}

// Confirmation is a signed subscription confirmation.
func (s *SNS) Confirmation(at time.Time) bounce.Envelope {
	e := bounce.Envelope{
		Type: bounce.SubscriptionConfirmation, MessageId: "55555555-6666-7777-8888-999999999999",
		Token: "test-token", TopicArn: Topic, Message: "You have chosen to subscribe.",
		SubscribeURL: "https://" + Host + "/?Action=ConfirmSubscription&TopicArn=x&Token=test-token",
		Timestamp:    at.UTC().Format("2006-01-02T15:04:05.000Z"),
	}
	s.Sign(&e)
	return e
}

// Sign signs e as SNS does (signature version 2), written here from
// SNS's documentation rather than shared with the verifier.
func (s *SNS) Sign(e *bounce.Envelope) {
	e.SignatureVersion = "2"
	e.SigningCertURL = CertURL
	var lines []string
	if e.Type == bounce.Notification {
		lines = []string{"Message", e.Message, "MessageId", e.MessageId}
		if e.Subject != "" {
			lines = append(lines, "Subject", e.Subject)
		}
		lines = append(lines, "Timestamp", e.Timestamp, "TopicArn", e.TopicArn, "Type", e.Type)
	} else {
		lines = []string{"Message", e.Message, "MessageId", e.MessageId, "SubscribeURL", e.SubscribeURL,
			"Timestamp", e.Timestamp, "Token", e.Token, "TopicArn", e.TopicArn, "Type", e.Type}
	}
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n") + "\n"))
	sig, err := rsa.SignPKCS1v15(rand.Reader, s.key, crypto.SHA256, sum[:])
	if err != nil {
		panic(err)
	}
	e.Signature = base64.StdEncoding.EncodeToString(sig)
}
