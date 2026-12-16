package outbox_test

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/smtp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sfdeloach/lineup/internal/outbox"
)

const (
	smtpUser = "AKIAEXAMPLEUSER"
	smtpPass = "example-password-value"
)

// testCert is a self-signed certificate for 127.0.0.1 and localhost,
// and a pool trusting it.
func testCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "fake smtp"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		DNSNames:     []string{"localhost"},
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:         true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(c)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

// authSMTP is an SMTP server that demands AUTH PLAIN, like SES's
// endpoint, optionally offering STARTTLS.
type authSMTP struct {
	ln       net.Listener
	cert     *tls.Certificate // nil: no STARTTLS
	mu       sync.Mutex
	authSeen bool   // an AUTH command arrived
	authTLS  bool   // ...over TLS
	creds    string // the user and password it carried
	data     int    // messages accepted
}

func newAuthSMTP(t *testing.T, listen string, cert *tls.Certificate) *authSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		t.Skipf("can't listen on %s: %v", listen, err)
	}
	s := &authSMTP{ln: ln, cert: cert}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return s
}

func (s *authSMTP) serve(c net.Conn) {
	defer func() { c.Close() }()
	r := bufio.NewReader(c)
	say := func(line string) { fmt.Fprintf(c, "%s\r\n", line) }
	secure, authed := false, false
	say("220 fake ESMTP")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.TrimSpace(line)
		up := strings.ToUpper(cmd)
		switch {
		case strings.HasPrefix(up, "EHLO"):
			fmt.Fprintf(c, "250-fake\r\n")
			if s.cert != nil && !secure {
				fmt.Fprintf(c, "250-STARTTLS\r\n")
			}
			say("250 AUTH PLAIN LOGIN")
		case up == "STARTTLS" && s.cert != nil:
			say("220 go ahead")
			tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{*s.cert}})
			if err := tc.Handshake(); err != nil {
				return
			}
			c, r, secure = tc, bufio.NewReader(tc), true
		case strings.HasPrefix(up, "AUTH PLAIN"):
			raw, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(cmd[len("AUTH PLAIN"):]))
			parts := strings.Split(string(raw), "\x00")
			s.mu.Lock()
			s.authSeen, s.authTLS = true, secure
			if len(parts) == 3 {
				s.creds = parts[1] + ":" + parts[2]
			}
			ok := s.creds == smtpUser+":"+smtpPass
			s.mu.Unlock()
			if !ok {
				say("535 Authentication Credentials Invalid for " + parts[1]) // quotes the user, as some servers do
				continue
			}
			authed = true
			say("235 Authentication successful")
		case strings.HasPrefix(up, "AUTH"):
			s.mu.Lock()
			s.authSeen = true
			s.mu.Unlock()
			say("504 only PLAIN here")
		case strings.HasPrefix(up, "MAIL FROM"):
			if !authed {
				say("530 Authentication required")
				continue
			}
			say("250 ok")
		case up == "DATA":
			say("354 go ahead")
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
			}
			s.mu.Lock()
			s.data++
			s.mu.Unlock()
			say("250 Ok 0100018c-0a1b2c3d-auth-4e5f-000000")
		case up == "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

func (s *authSMTP) sender(pool *x509.CertPool, user, pass string) outbox.SMTPSender {
	host, _, _ := net.SplitHostPort(s.ln.Addr().String())
	return outbox.SMTPSender{Addr: s.ln.Addr().String(), From: from,
		Auth: smtp.PlainAuth("", user, pass, host), TLS: &tls.Config{RootCAs: pool}}
}

// NOT-13, NFR-4: with credentials, the sender upgrades to TLS before
// AUTH, and the server receives the right user and password.
func TestSMTPAuthOverSTARTTLS(t *testing.T) {
	cert, pool := testCert(t)
	srv := newAuthSMTP(t, "127.0.0.1:0", &cert)
	id, err := srv.sender(pool, smtpUser, smtpPass).Send(context.Background(), msg)
	if err != nil {
		t.Fatal(err)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if !srv.authTLS || srv.creds != smtpUser+":"+smtpPass || srv.data != 1 {
		t.Errorf("auth over TLS %v, creds %q, %d messages", srv.authTLS, srv.creds, srv.data)
	}
	if id != "0100018c-0a1b2c3d-auth-4e5f-000000" {
		t.Errorf("provider ID %q", id)
	}
}

// A certificate the sender doesn't trust stops it before AUTH.
func TestSMTPAuthUntrustedCert(t *testing.T) {
	cert, _ := testCert(t)
	_, otherPool := testCert(t)
	srv := newAuthSMTP(t, "127.0.0.1:0", &cert)
	if _, err := srv.sender(otherPool, smtpUser, smtpPass).Send(context.Background(), msg); err == nil {
		t.Fatal("sent to a server with an untrusted certificate")
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if srv.authSeen {
		t.Error("credentials sent before the certificate was trusted")
	}
}

// Wrong credentials fail with an error that doesn't quote the user,
// even when the server's reply does.
func TestSMTPAuthRefused(t *testing.T) {
	cert, pool := testCert(t)
	srv := newAuthSMTP(t, "127.0.0.1:0", &cert)
	_, err := srv.sender(pool, smtpUser, "wrong-password").Send(context.Background(), msg)
	if err == nil {
		t.Fatal("wrong password accepted")
	}
	if !strings.Contains(err.Error(), "refused the SMTP credentials (535)") ||
		strings.Contains(err.Error(), "EXAMPLE") || strings.Contains(err.Error(), "wrong-password") {
		t.Errorf("err = %v", err)
	}
}

// NFR-4: a server off this machine that doesn't offer STARTTLS never
// gets the credentials. It needs a non-loopback address on this
// machine; skipped where there is none.
func TestSMTPAuthRefusesWithoutTLS(t *testing.T) {
	ip := nonLoopbackIP(t)
	srv := newAuthSMTP(t, net.JoinHostPort(ip, "0"), nil)
	_, err := srv.sender(nil, smtpUser, smtpPass).Send(context.Background(), msg)
	if !errors.Is(err, outbox.ErrNoTLS) {
		t.Fatalf("err = %v, want ErrNoTLS", err)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if srv.authSeen || srv.creds != "" {
		t.Error("credentials sent in the clear")
	}
}

// On this machine (a local relay) credentials may go without TLS, as
// smtp.PlainAuth allows.
func TestSMTPAuthLoopbackWithoutTLS(t *testing.T) {
	srv := newAuthSMTP(t, "127.0.0.1:0", nil)
	if _, err := srv.sender(nil, smtpUser, smtpPass).Send(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
}

func nonLoopbackIP(t *testing.T) string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skip(err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && n.IP.To4() != nil && !n.IP.IsLinkLocalUnicast() {
			return n.IP.String()
		}
	}
	t.Skip("no non-loopback IPv4 address on this machine")
	return ""
}
