package rrc_test

import (
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/sources/rrc"
)

// TestParseGoDriveListing_fixture pins the JSF listing parser against markup
// trimmed verbatim from the live share.
func TestParseGoDriveListing_fixture(t *testing.T) {
	listing, err := rrc.ParseGoDriveListing(loadFixture(t, "godrive_listing.html"))
	if err != nil {
		t.Fatalf("ParseGoDriveListing: %v", err)
	}
	if listing.ViewState != "testViewState/abc123=" {
		t.Errorf("ViewState = %q", listing.ViewState)
	}
	if len(listing.Files) != 3 {
		t.Fatalf("len(Files) = %d, want 3", len(listing.Files))
	}

	f, ok := listing.Find("daf420.dat")
	if !ok {
		t.Fatal("daf420.dat not found")
	}
	if f.SubmitParam != "fileTable:0:j_id_2f" {
		t.Errorf("SubmitParam = %q", f.SubmitParam)
	}
	wantMod := time.Date(2026, 8, 8, 9, 45, 46, 0, time.UTC)
	if !f.Modified.Equal(wantMod) {
		t.Errorf("Modified = %v, want %v", f.Modified, wantMod)
	}
	if f.Size != "658.34 KB" {
		t.Errorf("Size = %q", f.Size)
	}

	// Archive rows parse too — they are the backfill inventory.
	if _, ok := listing.Find("daf420.dat.01-01-2018"); !ok {
		t.Errorf("archive file not found in listing")
	}
}

// TestParseGoDriveListing_failsLoudly: a page without the JSF machinery (a
// withdrawn share, an error page) must error rather than report an empty
// share.
func TestParseGoDriveListing_failsLoudly(t *testing.T) {
	for name, body := range map[string]string{
		"empty":        "",
		"error page":   "<html><body>File not found</body></html>",
		"no file rows": `<input type="hidden" name="javax.faces.ViewState" value="vs" /><table></table>`,
	} {
		if _, err := rrc.ParseGoDriveListing([]byte(body)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
