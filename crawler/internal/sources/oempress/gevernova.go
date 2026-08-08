package oempress

import (
	"bytes"
	"errors"
	"net/url"
	"strings"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// GEVernovaSlug is the [PressRelease.Publisher] value for GE Vernova and the
// first part of every natural key its adapter emits.
const GEVernovaSlug = "gevernova"

// DefaultGEVernovaFeedURL is the GE Vernova News press-release RSS feed.
//
// Verified 2026-08-08: HTTP 200, application/rss+xml, 20 items, every one a
// /news/press-releases/ article. This is the feed linked from the media hub as
// /news/subscribe/all/rss.xml. It is NOT the site-wide /rss.xml, which also
// answers 200 but serves investor events — see [KnownUnavailable].
const DefaultGEVernovaFeedURL = "https://www.gevernova.com/news/subscribe/all/rss.xml"

// gevPressPath is the URL path fragment that marks a GE Vernova press-release
// article. Matched as a fragment rather than a prefix because the feed has
// been observed to emit a doubled prefix ("/news/news/press-releases/...",
// 2026-08-08) that still resolves to a press release.
const gevPressPath = "/news/press-releases/"

// gevBodyClass wraps the press-release prose on a GE Vernova article page.
// The "About GE Vernova" boilerplate lives outside it, in
// article-about-container, so extracting this div excludes it for free.
// Verified against live pages on 2026-08-08.
const gevBodyClass = "article-text-content"

// GEVernova is the GE Vernova publisher adapter: RSS discovery, JSON-LD +
// themed-div article extraction. It implements [Publisher].
type GEVernova struct {
	indexURL string
}

// NewGEVernova returns the GE Vernova adapter. An empty indexURL means
// [DefaultGEVernovaFeedURL]; tests point it at an httptest server.
func NewGEVernova(indexURL string) *GEVernova {
	if indexURL == "" {
		indexURL = DefaultGEVernovaFeedURL
	}
	return &GEVernova{indexURL: indexURL}
}

// compile-time assertion that the contract is satisfied.
var _ Publisher = (*GEVernova)(nil)

// Slug returns [GEVernovaSlug].
func (p *GEVernova) Slug() string { return GEVernovaSlug }

// IndexURL returns the configured RSS feed URL.
func (p *GEVernova) IndexURL() string { return p.indexURL }

// ParseIndex decodes the RSS feed into article entries. The item title and
// pubDate ride along so the parse stage has a fallback ObservedAt; the item
// description does not, because the feed truncates it mid-sentence and a
// silently cut-off dek is worse than none.
func (p *GEVernova) ParseIndex(body []byte) ([]IndexEntry, error) {
	items, err := ParseRSS(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	out := make([]IndexEntry, 0, len(items))
	for _, it := range items {
		out = append(out, IndexEntry{
			URL:         field.Norm(it.Link),
			Title:       field.Norm(it.Title),
			PublishedAt: ParseRSSTime(it.PubDate),
		})
	}
	return out, nil
}

// WantsArticle reports whether a feed URL is a press-release article.
func (p *GEVernova) WantsArticle(u *url.URL) bool {
	return strings.Contains(u.Path, gevPressPath)
}

// ParseArticle extracts one press release from a stored GE Vernova page.
//
// Title and dates come from the JSON-LD NewsArticle block every press page
// embeds; the body is the text of the article-text-content div. GE Vernova
// publishes no dek on the page, so Dek is empty by design.
func (p *GEVernova) ParseArticle(body []byte, pageURL string) (Article, error) {
	meta, found, err := ExtractNewsArticle(body)
	if err != nil {
		return Article{}, err
	}
	if !found {
		return Article{}, ErrNotAnArticle
	}
	texts, err := ClassTexts(body, gevBodyClass)
	if err != nil {
		return Article{}, err
	}
	return Article{
		Title:       meta.Headline,
		Body:        strings.Join(texts, "\n\n"),
		PublishedAt: meta.PublishedAt,
		UpdatedAt:   meta.ModifiedAt,
	}, nil
}

// ErrNotAnArticle is returned by a publisher's ParseArticle for a page with no
// NewsArticle structured data. It is expected — discovery documents list
// section and landing pages alongside articles — and the parse stage treats it
// as a logged no-op, not a failure.
var ErrNotAnArticle = errors.New("oempress: page carries no NewsArticle structured data")
