package oempress_test

import (
	"bytes"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/sources/oempress"
)

// mustParse parses a URL or fails the test.
func mustParse(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return u
}

func TestParseRSSTime(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want time.Time
	}{
		{
			// Observed live 2026-08-08: Drupal splits the offset onto its own
			// line inside the element.
			name: "GE Vernova pubDate with embedded newline",
			in:   "Tue, 04 Aug 2026 07:30:21\n +0000",
			want: time.Date(2026, 8, 4, 7, 30, 21, 0, time.UTC),
		},
		{
			name: "plain RFC1123Z",
			in:   "Mon, 20 Jul 2026 07:50:17 +0000",
			want: time.Date(2026, 7, 20, 7, 50, 17, 0, time.UTC),
		},
		{
			name: "single-digit day",
			in:   "Mon, 4 Aug 2026 07:30:21 -0400",
			want: time.Date(2026, 8, 4, 11, 30, 21, 0, time.UTC),
		},
		{
			name: "named zone",
			in:   "Mon, 20 Jul 2026 07:50:17 UTC",
			want: time.Date(2026, 7, 20, 7, 50, 17, 0, time.UTC),
		},
		{name: "empty", in: "", want: time.Time{}},
		{name: "garbage", in: "not a date", want: time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := oempress.ParseRSSTime(tt.in); !got.Equal(tt.want) {
				t.Errorf("ParseRSSTime(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestParseRSS_realFeedFixture(t *testing.T) {
	t.Parallel()

	items, err := oempress.ParseRSS(bytes.NewReader(fixture(t, "gevernova_feed.xml")))
	if err != nil {
		t.Fatalf("ParseRSS: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("got %d items, want 3", len(items))
	}
	first := items[0]
	if !strings.Contains(first.Link, "/news/press-releases/ge-vernova-expands-wind-footprint-india") {
		t.Errorf("first link = %q", first.Link)
	}
	if !strings.Contains(first.Title, "163.4 MW order") {
		t.Errorf("first title = %q", first.Title)
	}
	got := oempress.ParseRSSTime(first.PubDate)
	want := time.Date(2026, 8, 4, 7, 30, 21, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("first pubDate = %v, want %v (raw %q)", got, want, first.PubDate)
	}
}

func TestParseRSS_notAFeed(t *testing.T) {
	t.Parallel()
	_, err := oempress.ParseRSS(strings.NewReader(`<html><body>error page</body></html>`))
	if err == nil {
		t.Fatal("an HTML error page decoded as a feed; it must fail loudly")
	}
}

func TestParseURLSet_realSitemapFixture(t *testing.T) {
	t.Parallel()

	urls, err := oempress.ParseURLSet(bytes.NewReader(fixture(t, "siemens_sitemap.xml")))
	if err != nil {
		t.Fatalf("ParseURLSet: %v", err)
	}
	if len(urls) != 5 {
		t.Fatalf("got %d URLs, want 5", len(urls))
	}
	for _, u := range urls {
		if !u.LastMod.IsZero() {
			t.Errorf("%s carries a lastmod; the live sitemap publishes none and the fixture mirrors it", u.Loc)
		}
	}
}

func TestParseURLSet_indexIsAnError(t *testing.T) {
	t.Parallel()
	_, err := oempress.ParseURLSet(strings.NewReader(
		`<?xml version="1.0"?><sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` +
			`<sitemap><loc>https://example.com/a.xml</loc></sitemap></sitemapindex>`))
	if err == nil {
		t.Fatal("a sitemapindex decoded as a urlset; being pointed one level too high must fail loudly")
	}
}

func TestCanonicalURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in, want string
	}{
		{"https://WWW.Example.com/News/Press/", "https://www.example.com/News/Press"},
		{"https://example.com:443/a", "https://example.com/a"},
		{"https://example.com:8443/a", "https://example.com:8443/a"},
		{"https://example.com/a?utm_source=x#frag", "https://example.com/a"},
		{"https://example.com/", "https://example.com/"},
	}
	for _, tt := range tests {
		got, err := oempress.CanonicalURL(tt.in)
		if err != nil {
			t.Errorf("CanonicalURL(%q): %v", tt.in, err)
			continue
		}
		if got != tt.want {
			t.Errorf("CanonicalURL(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
	if _, err := oempress.CanonicalURL("ftp://example.com/x"); err == nil {
		t.Error("a non-HTTP URL canonicalised; it must be refused")
	}
}

func TestGEVernova_parseArticleFixture(t *testing.T) {
	t.Parallel()

	pub := oempress.NewGEVernova("")
	art, err := pub.ParseArticle(fixture(t, "gevernova_article.html"),
		"https://www.gevernova.com/news/press-releases/hawaiian-electric-order-ge-vernova-aeroderivative-turbine-hawaii-power")
	if err != nil {
		t.Fatalf("ParseArticle: %v", err)
	}
	if want := "Hawaiian Electric orders GE Vernova aeroderivative packages to help Hawaii’s power remain stable and uninterrupted"; art.Title != want {
		t.Errorf("Title = %q, want %q", art.Title, want)
	}
	// datePublished is "2026-07-20T03:50:17-0400" — an RFC 3339 offset without
	// the colon, which time.RFC3339 refuses.
	if want := time.Date(2026, 7, 20, 7, 50, 17, 0, time.UTC); !art.PublishedAt.Equal(want) {
		t.Errorf("PublishedAt = %v, want %v", art.PublishedAt, want)
	}
	if want := time.Date(2026, 7, 21, 12, 39, 11, 0, time.UTC); !art.UpdatedAt.Equal(want) {
		t.Errorf("UpdatedAt = %v, want %v", art.UpdatedAt, want)
	}
	if art.Dek != "" {
		t.Errorf("Dek = %q; GE Vernova pages publish no dek and the truncated RSS teaser must not be substituted", art.Dek)
	}
	for _, want := range []string{
		"secured a contract with",
		"six LM6000VELOX",
		"250 megawatts (MW) of firm power",
	} {
		if !strings.Contains(art.Body, want) {
			t.Errorf("Body is missing %q", want)
		}
	}
	for _, boiler := range []string{
		"About GE Vernova",       // about-container boilerplate
		"Skip to main content",   // chrome
		"GE Vernova Footer Logo", // footer body-field noise
		"Investor inquiries",     // media-contacts block
		"hero-article-title",     // markup must not leak
		"Financial editors",      // notes-to-editors block
	} {
		if strings.Contains(art.Body, boiler) {
			t.Errorf("Body contains boilerplate %q", boiler)
		}
	}
}

func TestSiemensEnergy_parseArticleFixture(t *testing.T) {
	t.Parallel()

	pub := oempress.NewSiemensEnergy("")
	art, err := pub.ParseArticle(fixture(t, "siemens_article.html"),
		"https://www.siemens-energy.com/global/en/home/press-releases/siemens-energy-to-increase-oman-s-energy-production-by-20-percen.html")
	if err != nil {
		t.Fatalf("ParseArticle: %v", err)
	}
	if want := "Siemens Energy to increase Oman’s energy production by 20 percent"; art.Title != want {
		t.Errorf("Title = %q, want %q", art.Title, want)
	}
	if want := time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC); !art.PublishedAt.Equal(want) {
		t.Errorf("PublishedAt = %v, want %v", art.PublishedAt, want)
	}
	if art.Location != "Muscat/Berlin" {
		t.Errorf("Location = %q, want %q", art.Location, "Muscat/Berlin")
	}
	// The dek is the JSON-LD description, served as an HTML fragment and
	// stripped here.
	if !strings.Contains(art.Dek, "Misfah and Duqm Independent Power Producer") {
		t.Errorf("Dek = %q", art.Dek)
	}
	if strings.Contains(art.Dek, "<p>") {
		t.Errorf("Dek still carries HTML: %q", art.Dek)
	}
	for _, want := range []string{
		"The power plants will support Oman’s growing need",
		"SGT5-4000F gas turbines will be manufactured in Berlin",
	} {
		if !strings.Contains(art.Body, want) {
			t.Errorf("Body is missing %q", want)
		}
	}
	for _, boiler := range []string{
		"one of the world’s leading energy technology companies", // About boilerplate
		"Press", // nav
	} {
		if strings.Contains(art.Body, boiler) {
			t.Errorf("Body contains boilerplate %q", boiler)
		}
	}
}

func TestParseArticle_pageWithoutArticleStructure(t *testing.T) {
	t.Parallel()

	for _, pub := range []oempress.Publisher{oempress.NewGEVernova(""), oempress.NewSiemensEnergy("")} {
		_, err := pub.ParseArticle([]byte(`<html><body><h1>Press releases</h1><p>listing page</p></body></html>`), "https://example.com/press")
		if err == nil {
			t.Errorf("%s: a page with no NewsArticle parsed; want ErrNotAnArticle", pub.Slug())
			continue
		}
		if err != oempress.ErrNotAnArticle && !strings.Contains(err.Error(), "NewsArticle") {
			t.Errorf("%s: err = %v, want ErrNotAnArticle", pub.Slug(), err)
		}
	}
}

func TestWantsArticle(t *testing.T) {
	t.Parallel()

	gev := oempress.NewGEVernova("")
	sie := oempress.NewSiemensEnergy("")
	tests := []struct {
		pub  oempress.Publisher
		url  string
		want bool
	}{
		{gev, "https://www.gevernova.com/news/press-releases/some-order", true},
		// Observed live: the feed emits a doubled prefix that still resolves.
		{gev, "https://www.gevernova.com/news/news/press-releases/sustainability-report", true},
		{gev, "https://www.gevernova.com/investors/events/earnings-webcast", false},
		{sie, "https://www.siemens-energy.com/global/en/home/press-releases/some-order.html", true},
		// The listing page itself is not an article.
		{sie, "https://www.siemens-energy.com/global/en/home/press-releases.html", false},
		{sie, "https://www.siemens-energy.com/global/en/home/energy-transition.html", false},
	}
	for _, tt := range tests {
		u := mustParse(t, tt.url)
		if got := tt.pub.WantsArticle(u); got != tt.want {
			t.Errorf("%s.WantsArticle(%s) = %v, want %v", tt.pub.Slug(), tt.url, got, tt.want)
		}
	}
}
