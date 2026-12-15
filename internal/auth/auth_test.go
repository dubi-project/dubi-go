package auth

import (
	"errors"
	"testing"
	"time"

	. "github.com/dubi-project/dubi-go/base"
)

func TestTokenRoundTripAndRevoke(t *testing.T) {
	s := New()
	raw, issued, err := s.Issue(Token{Auth: true, Kind: "user", Payload: Map{"id": "u-1"}})
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.Verify(raw)
	if err != nil {
		t.Fatal(err)
	}
	if token.ID == "" || token.ID != issued.ID || !token.Auth || token.Kind != "user" || token.Payload["id"] != "u-1" {
		t.Fatalf("token = %#v", token)
	}
	if err := s.Revoke(token.ID, token.Expires); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(raw); !errors.Is(err, ErrRevoked) {
		t.Fatalf("verify after revoke = %v, want %v", err, ErrRevoked)
	}
	s.ClearRevoked()
	if _, err := s.Verify(raw); err != nil {
		t.Fatalf("verify after clearing revocations = %v", err)
	}
	if err := s.Revoke(" "); !errors.Is(err, ErrIDRequired) {
		t.Fatalf("revoke without ID = %v", err)
	}
}

func TestExpiredAndForeignTokens(t *testing.T) {
	s := New()
	if raw, _, err := s.Issue(Token{Expires: time.Now().Add(-time.Second).Unix()}); err == nil || raw != "" {
		t.Fatalf("expired issue = %q, %v", raw, err)
	}
	raw, _, err := s.Issue(Token{Auth: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New().Verify(raw); !errors.Is(err, ErrInvalid) {
		t.Fatalf("token from another secret = %v", err)
	}
	if _, err := s.Verify("dubi1.bad"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("malformed token = %v", err)
	}
}

func TestConfigure(t *testing.T) {
	a, b := New(), New()
	if err := a.Configure(Map{"secret": "shared", "cookie": "sid", "ttl": "2h"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Configure(Map{"secret": "shared", "ttl": int64(60)}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"key", "cookie_name", "expire", "expires"} {
		if err := New().Configure(Map{key: "x"}); err == nil {
			t.Errorf("accepted unknown field %q", key)
		}
	}
	if a.Cookie() != "sid" || a.TTL() != 2*time.Hour || b.Cookie() != DefaultCookie || b.TTL() != time.Minute {
		t.Fatalf("a = %q %v, b = %q %v", a.Cookie(), a.TTL(), b.Cookie(), b.TTL())
	}
	raw, _, err := a.Issue(Token{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Verify(raw); err != nil {
		t.Fatalf("same secret = %v", err)
	}
}
