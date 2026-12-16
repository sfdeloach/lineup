package outbox

import "testing"

func TestLoopback(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost": true, "127.0.0.1": true, "127.1.2.3": true, "::1": true,
		"email-smtp.us-east-1.amazonaws.com": false, "192.0.2.10": false, "2001:db8::1": false, "": false,
		"localhost.example.org": false,
	} {
		if got := loopback(host); got != want {
			t.Errorf("loopback(%q) = %v", host, got)
		}
	}
}
