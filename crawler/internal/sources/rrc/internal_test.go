package rrc

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/matt/energy-crawler/internal/core"
)

// TestFindDatasetLink resolves the daily-file label against index markup
// trimmed from the live page, including its wrapped-across-lines label.
func TestFindDatasetLink(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("testdata", "datasets_index.html"))
	if err != nil {
		t.Fatal(err)
	}
	link, ok := findDatasetLink(body, DailyPermitsLabel)
	if !ok {
		t.Fatalf("label %q not found", DailyPermitsLabel)
	}
	if link != DefaultDailyPermitsLinkURL {
		t.Errorf("link = %q, want %q", link, DefaultDailyPermitsLinkURL)
	}

	// A label that is a strict prefix of another row must not match it.
	link, ok = findDatasetLink(body, "Drilling Permit Master")
	if !ok || link != "https://mft.rrc.texas.gov/link/e99fbe81-40cd-4a79-b992-9fc71d0f06d4" {
		t.Errorf("Drilling Permit Master resolved to %q (ok=%v)", link, ok)
	}

	if _, ok := findDatasetLink(body, "No Such Dataset"); ok {
		t.Errorf("nonexistent label resolved")
	}
}

// TestSessionCookie extracts JSESSIONID from a flattened Set-Cookie header and
// fails loudly when it is absent.
func TestSessionCookie(t *testing.T) {
	resp := &core.Response{Headers: map[string]string{
		"Set-Cookie": "JSESSIONID=ABC123; Path=/; Secure; HttpOnly",
	}}
	got, err := sessionCookie(resp)
	if err != nil {
		t.Fatalf("sessionCookie: %v", err)
	}
	if got != "JSESSIONID=ABC123" {
		t.Errorf("cookie = %q", got)
	}

	if _, err := sessionCookie(&core.Response{Headers: map[string]string{
		"Set-Cookie": "oam.Flash.RENDERMAP.TOKEN=x; Path=/",
	}}); err == nil {
		t.Errorf("no error for missing JSESSIONID")
	}
}

// TestLooksLikeDailyFile guards the stored-error-page failure mode.
func TestLooksLikeDailyFile(t *testing.T) {
	if !looksLikeDailyFile([]byte("010916248990...")) {
		t.Errorf("real prefix rejected")
	}
	for _, bad := range []string{"", "<html>", "01ABCDEFG", "990916248"} {
		if looksLikeDailyFile([]byte(bad)) {
			t.Errorf("accepted %q", bad)
		}
	}
}
