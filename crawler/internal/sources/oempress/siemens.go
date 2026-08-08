package oempress

import (
	"bytes"
	"net/url"
	"strings"
)

// SiemensEnergySlug is the [PressRelease.Publisher] value for Siemens Energy.
const SiemensEnergySlug = "siemensenergy"

// DefaultSiemensEnergyIndexURL is the Siemens Energy global-English sitemap.
//
// Verified 2026-08-08: a plain <urlset> of 967 URLs, 350 of them under
// /global/en/home/press-releases/, with no <lastmod> on any entry. It is
// declared (one level up, as sitemap.xml → per-locale children) in
// robots.txt, which disallows only /xy/.
//
// A sitemap rather than a feed because that is all there is: the press hub
// (/global/en/home/press.html) renders its release list client-side, exposes
// no RSS, and press.siemens-energy.com 301s back to it. The sitemap is the
// one server-rendered, robots-sanctioned enumeration of press URLs the site
// offers.
const DefaultSiemensEnergyIndexURL = "https://www.siemens-energy.com/global/en.sitemap.xml"

// siemensPressPrefix is the URL path prefix of a Siemens Energy press-release
// article. The trailing slash keeps the listing page itself
// (/global/en/home/press-releases.html) out.
const siemensPressPrefix = "/global/en/home/press-releases/"

// siemensBodyClass wraps each block of press-release prose on a Siemens
// Energy (AEM) article page; siemensBoilerplateClass wraps the "About Siemens
// Energy" block, which also contains an aem-richtext and must be excluded.
// Verified against live pages on 2026-08-08.
const (
	siemensBodyClass        = "aem-richtext"
	siemensBoilerplateClass = "aem-boilerplate-text"
)

// SiemensEnergy is the Siemens Energy publisher adapter: sitemap discovery,
// JSON-LD + themed-div article extraction. It implements [Publisher].
type SiemensEnergy struct {
	indexURL string
}

// NewSiemensEnergy returns the Siemens Energy adapter. An empty indexURL means
// [DefaultSiemensEnergyIndexURL]; tests point it at an httptest server.
func NewSiemensEnergy(indexURL string) *SiemensEnergy {
	if indexURL == "" {
		indexURL = DefaultSiemensEnergyIndexURL
	}
	return &SiemensEnergy{indexURL: indexURL}
}

// compile-time assertion that the contract is satisfied.
var _ Publisher = (*SiemensEnergy)(nil)

// Slug returns [SiemensEnergySlug].
func (p *SiemensEnergy) Slug() string { return SiemensEnergySlug }

// IndexURL returns the configured sitemap URL.
func (p *SiemensEnergy) IndexURL() string { return p.indexURL }

// ParseIndex decodes the sitemap urlset into article entries. The entries
// carry no dates — the sitemap publishes no <lastmod> — so ordering and
// freshness come entirely from the article pages' own JSON-LD.
func (p *SiemensEnergy) ParseIndex(body []byte) ([]IndexEntry, error) {
	urls, err := ParseURLSet(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	out := make([]IndexEntry, 0, len(urls))
	for _, u := range urls {
		out = append(out, IndexEntry{URL: u.Loc, PublishedAt: u.LastMod})
	}
	return out, nil
}

// WantsArticle reports whether a sitemap URL is a press-release article.
func (p *SiemensEnergy) WantsArticle(u *url.URL) bool {
	return strings.HasPrefix(u.Path, siemensPressPrefix)
}

// ParseArticle extracts one press release from a stored Siemens Energy page.
//
// Title, dates, dek and dateline come from the JSON-LD NewsArticle block
// (description is served as an HTML fragment and is stripped); the body is
// the text of the aem-richtext blocks outside the About-the-company
// boilerplate.
func (p *SiemensEnergy) ParseArticle(body []byte, pageURL string) (Article, error) {
	meta, found, err := ExtractNewsArticle(body)
	if err != nil {
		return Article{}, err
	}
	if !found {
		return Article{}, ErrNotAnArticle
	}
	texts, err := ClassTexts(body, siemensBodyClass, siemensBoilerplateClass)
	if err != nil {
		return Article{}, err
	}
	return Article{
		Title:       meta.Headline,
		Dek:         StripHTML(meta.Description),
		Body:        strings.Join(texts, "\n\n"),
		Location:    meta.Location,
		PublishedAt: meta.PublishedAt,
		UpdatedAt:   meta.ModifiedAt,
	}, nil
}
