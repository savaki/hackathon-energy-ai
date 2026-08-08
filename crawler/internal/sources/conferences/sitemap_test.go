package conferences_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/sources/conferences"
)

func TestParseSitemap_kindsAndEntries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		fixture    string
		body       string
		wantKind   conferences.SitemapKind
		wantCount  int
		wantFirst  string
		wantErr    error
		wantErrSub string
	}{
		{
			name: "a captured sitemap index", fixture: "clarion_sitemap_index.xml",
			wantKind: conferences.SitemapIndex, wantCount: 6,
			wantFirst: "https://www.powergen.com/__media/sitemap_pages.xml",
		},
		{
			name: "a captured speakers urlset", fixture: "clarion_sitemap_speakers.xml",
			wantKind: conferences.SitemapURLSet, wantCount: 5,
			wantFirst: "https://www.powergen.com/speakers",
		},
		{
			name:     "an empty but well-formed urlset is legal",
			body:     `<?xml version="1.0"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"></urlset>`,
			wantKind: conferences.SitemapURLSet, wantCount: 0,
		},
		{
			name:     "an empty but well-formed index is legal",
			body:     `<?xml version="1.0"?><sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"></sitemapindex>`,
			wantKind: conferences.SitemapIndex, wantCount: 0,
		},
		{
			name:     "entries with an empty loc are dropped, not emitted as unfetchable jobs",
			body:     `<urlset><url><loc></loc></url><url><loc>https://x.example/a</loc></url></urlset>`,
			wantKind: conferences.SitemapURLSet, wantCount: 1, wantFirst: "https://x.example/a",
		},
		{
			name:     "whitespace inside loc is trimmed",
			body:     "<urlset><url><loc>\n  https://x.example/a  \n</loc></url></urlset>",
			wantKind: conferences.SitemapURLSet, wantCount: 1, wantFirst: "https://x.example/a",
		},
		{
			// A CMS answers an unpublished section with an HTML error page at
			// HTTP 200. Decoding it to zero entries would look like an event
			// with no speakers.
			name:    "an HTML page is not a sitemap",
			body:    `<html><body><h1>Not found</h1></body></html>`,
			wantErr: conferences.ErrNotASitemap,
		},
		{
			name: "malformed XML is a decode error", body: `<urlset><url><loc>`,
			wantErrSub: "decode sitemap",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			body := tt.body
			if tt.fixture != "" {
				body = string(fixture(t, tt.fixture))
			}
			got, err := conferences.ParseSitemap(strings.NewReader(body))
			switch {
			case tt.wantErr != nil:
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				return
			case tt.wantErrSub != "":
				if err == nil || !strings.Contains(err.Error(), tt.wantErrSub) {
					t.Fatalf("err = %v, want it to mention %q", err, tt.wantErrSub)
				}
				return
			case err != nil:
				t.Fatalf("ParseSitemap: %v", err)
			}
			if got.Kind != tt.wantKind {
				t.Errorf("Kind = %q, want %q", got.Kind, tt.wantKind)
			}
			if len(got.Entries) != tt.wantCount {
				t.Fatalf("entries = %d, want %d: %+v", len(got.Entries), tt.wantCount, got.Entries)
			}
			if tt.wantFirst != "" && got.Entries[0].Loc != tt.wantFirst {
				t.Errorf("first loc = %q, want %q", got.Entries[0].Loc, tt.wantFirst)
			}
		})
	}
}

// <lastmod> is why discovery goes through the sitemap rather than through link
// scraping: it is the publisher's own timestamp and becomes the record's
// ObservedAt.
func TestParseSitemap_lastModIsThePublishersOwnTimestamp(t *testing.T) {
	t.Parallel()

	sm, err := conferences.ParseSitemap(strings.NewReader(string(fixture(t, "clarion_sitemap_speakers.xml"))))
	if err != nil {
		t.Fatalf("ParseSitemap: %v", err)
	}
	want := time.Date(2026, 4, 24, 9, 13, 44, 0, time.UTC)
	var found bool
	for _, e := range sm.Entries {
		if e.Loc == "https://www.powergen.com/speakers/aimee-mills" {
			found = true
			if !e.LastMod.Equal(want) {
				t.Errorf("lastmod = %v, want %v", e.LastMod, want)
			}
		}
		if e.LastMod.IsZero() {
			t.Errorf("%s has no lastmod; the captured sitemap publishes one on every URL", e.Loc)
		}
	}
	if !found {
		t.Error("the aimee-mills URL is missing from the fixture")
	}
}

func TestParseSitemap_lastModFormats(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want time.Time
	}{
		{"RFC 3339 with Z, as observed", "2026-04-24T09:13:44Z", time.Date(2026, 4, 24, 9, 13, 44, 0, time.UTC)},
		{"RFC 3339 with an offset is normalised to UTC", "2026-04-24T09:13:44+02:00", time.Date(2026, 4, 24, 7, 13, 44, 0, time.UTC)},
		{"date only", "2026-04-24", time.Date(2026, 4, 24, 0, 0, 0, 0, time.UTC)},
		{"absent", "", time.Time{}},
		{"unparseable is dropped, not fatal", "last Tuesday", time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			body := `<urlset><url><loc>https://x.example/a</loc><lastmod>` + tt.in + `</lastmod></url></urlset>`
			sm, err := conferences.ParseSitemap(strings.NewReader(body))
			if err != nil {
				t.Fatalf("ParseSitemap: %v", err)
			}
			if len(sm.Entries) != 1 {
				t.Fatalf("entries = %d, want 1", len(sm.Entries))
			}
			if !sm.Entries[0].LastMod.Equal(tt.want) {
				t.Errorf("lastmod = %v, want %v", sm.Entries[0].LastMod, tt.want)
			}
		})
	}
}

// Truncation must be reported. A truncated crawl that reports success is
// indistinguishable from a complete one.
func TestParseSitemap_truncationIsReported(t *testing.T) {
	t.Parallel()

	var b strings.Builder
	b.WriteString("<urlset>")
	for i := range conferences.MaxSitemapEntries + 10 {
		b.WriteString("<url><loc>https://x.example/")
		b.WriteString(string(rune('a' + i%26)))
		b.WriteString(itoaTest(i))
		b.WriteString("</loc></url>")
	}
	b.WriteString("</urlset>")

	sm, err := conferences.ParseSitemap(strings.NewReader(b.String()))
	if err != nil {
		t.Fatalf("ParseSitemap: %v", err)
	}
	if !sm.Truncated {
		t.Error("Truncated = false after exceeding MaxSitemapEntries")
	}
	if len(sm.Entries) != conferences.MaxSitemapEntries {
		t.Errorf("entries = %d, want %d", len(sm.Entries), conferences.MaxSitemapEntries)
	}
}

func itoaTest(i int) string {
	if i == 0 {
		return "0"
	}
	var buf []byte
	for i > 0 {
		buf = append([]byte{byte('0' + i%10)}, buf...)
		i /= 10
	}
	return string(buf)
}
