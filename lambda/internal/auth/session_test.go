package auth

import (
	"testing"
	"time"
)

func TestSessionRoundTrip(t *testing.T) {
	secret := []byte("test-secret")
	now := time.Now()

	token := mintSession(secret, Session{Sub: "auth0|123", Email: "a@b.c", Exp: now.Add(time.Hour).Unix()})

	got, ok := verifySession(secret, token, now)
	if !ok {
		t.Fatal("expected valid session")
	}
	if got.Sub != "auth0|123" || got.Email != "a@b.c" {
		t.Fatalf("unexpected session: %+v", got)
	}
}

func TestSessionRejects(t *testing.T) {
	secret := []byte("test-secret")
	now := time.Now()
	valid := mintSession(secret, Session{Sub: "auth0|123", Exp: now.Add(time.Hour).Unix()})

	for name, token := range map[string]string{
		"tampered payload": "x" + valid,
		"tampered sig":     valid + "x",
		"wrong key":        mintSession([]byte("other"), Session{Sub: "auth0|123", Exp: now.Add(time.Hour).Unix()}),
		"no dot":           "garbage",
		"empty":            "",
	} {
		if _, ok := verifySession(secret, token, now); ok {
			t.Errorf("%s: expected rejection", name)
		}
	}

	expired := mintSession(secret, Session{Sub: "auth0|123", Exp: now.Add(-time.Minute).Unix()})
	if _, ok := verifySession(secret, expired, now); ok {
		t.Error("expired: expected rejection")
	}

	atBoundary := mintSession(secret, Session{Sub: "auth0|123", Exp: now.Unix()})
	if _, ok := verifySession(secret, atBoundary, now); ok {
		t.Error("expiry boundary: expected rejection")
	}

	emptySubject := mintSession(secret, Session{Exp: now.Add(time.Hour).Unix()})
	if _, ok := verifySession(secret, emptySubject, now); ok {
		t.Error("empty subject: expected rejection")
	}
}

func TestSanitizeReturnTo(t *testing.T) {
	for in, want := range map[string]string{
		"":                 "/",
		"/projects":        "/projects",
		"//evil.com":       "/",
		"https://evil.com": "/",
		"/a?b=c":           "/a?b=c",
	} {
		if got := sanitizeReturnTo(in); got != want {
			t.Errorf("sanitizeReturnTo(%q) = %q, want %q", in, got, want)
		}
	}
}
