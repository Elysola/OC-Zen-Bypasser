package auth

import "testing"

func TestRedact(t *testing.T) {
	if got := redact("12345678"); got != "****" {
		t.Fatalf("short: got %q", got)
	}
	if got := redact("123456789"); got != "1234****6789" {
		t.Fatalf("9 chars: got %q", got)
	}
	if got := redact("sk-1234567890abcd"); got != "sk-1****abcd" {
		t.Fatalf("prefix/suffix: got %q", got)
	}
}
