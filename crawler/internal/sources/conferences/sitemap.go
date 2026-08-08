package conferences

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// MaxSitemapBytes bounds a sitemap document. The sitemaps protocol caps an
// uncompressed sitemap at 50 MB and 50,000 URLs; the largest in scope is 52 KB.
// The cap is applied to the reader, not after decoding, because encoding/xml
// allocates as it goes.
const MaxSitemapBytes = 8 << 20

// MaxSitemapEntries bounds how many entries are returned from one document,
// independently of the byte cap: 50,000 URLs of a few hundred bytes each stays
// well under MaxSitemapBytes and would still fan out 50,000 fetch jobs.
const MaxSitemapEntries = 20_000

// SitemapKind distinguishes the two documents the protocol defines.
type SitemapKind string

const (
	// SitemapIndex is a <sitemapindex>: a list of child sitemaps.
	SitemapIndex SitemapKind = "index"
	// SitemapURLSet is a <urlset>: a list of page URLs.
	SitemapURLSet SitemapKind = "urlset"
)

// ErrNotASitemap is returned when a document is neither a <sitemapindex> nor a
// <urlset>.
//
// It exists so a sitemap URL that starts serving an HTML error page — which is
// what a CMS does when a section is unpublished — fails loudly instead of
// decoding to zero entries and looking like an event with no speakers.
var ErrNotASitemap = errors.New("conferences: document is neither a sitemapindex nor a urlset")

// SitemapEntry is one <loc> with its optional <lastmod>.
type SitemapEntry struct {
	// Loc is the absolute URL.
	Loc string
	// LastMod is the publisher's own last-modified time for it, or the zero
	// time when none was published. It becomes the ObservedAt of any record
	// parsed from that URL, which is the whole reason discovery goes through
	// the sitemap rather than through link scraping.
	LastMod time.Time
}

// Sitemap is a decoded sitemap document.
type Sitemap struct {
	// Kind is which of the two documents this was.
	Kind SitemapKind
	// Entries are the child sitemaps or page URLs, in document order.
	Entries []SitemapEntry
	// Truncated reports that [MaxSitemapEntries] was hit and entries were
	// dropped. Surfaced rather than silent: a truncated crawl that reports
	// success is indistinguishable from a complete one.
	Truncated bool
}

// sitemapDoc decodes both documents at once. The two schemas differ only in the
// element names, and the namespace is declared inconsistently in the wild, so
// matching is on local names with the namespace ignored.
type sitemapDoc struct {
	XMLName  xml.Name
	Sitemaps []sitemapNode `xml:"sitemap"`
	URLs     []sitemapNode `xml:"url"`
}

// sitemapNode is one <sitemap> or <url> element.
type sitemapNode struct {
	Loc     string `xml:"loc"`
	LastMod string `xml:"lastmod"`
}

// sitemapTimeLayouts are the formats the protocol permits (W3C Datetime).
// Observed live: "2026-04-24T09:13:44Z".
var sitemapTimeLayouts = []string{
	time.RFC3339,
	"2006-01-02T15:04:05",
	"2006-01-02T15:04Z07:00",
	"2006-01-02",
	"2006-01",
	"2006",
}

// ParseSitemap decodes a sitemap index or urlset.
//
// Entries with an empty <loc> are dropped rather than emitted: a fetch job with
// no URL is a job that can only fail. An unparseable <lastmod> is dropped to the
// zero time rather than failing the document, because losing 85 good URLs to one
// malformed date would be the wrong trade.
func ParseSitemap(r io.Reader) (Sitemap, error) {
	var doc sitemapDoc
	dec := xml.NewDecoder(io.LimitReader(r, MaxSitemapBytes))
	// Live sitemaps declare their encoding as UTF-8 and are, but a stray
	// non-UTF-8 byte must not panic the decoder.
	dec.Strict = false
	if err := dec.Decode(&doc); err != nil {
		return Sitemap{}, fmt.Errorf("conferences: decode sitemap: %w", err)
	}

	var out Sitemap
	var nodes []sitemapNode
	switch {
	case len(doc.Sitemaps) > 0:
		out.Kind, nodes = SitemapIndex, doc.Sitemaps
	case len(doc.URLs) > 0:
		out.Kind, nodes = SitemapURLSet, doc.URLs
	default:
		// An empty but correctly-named document is legal and simply has no
		// entries; anything else is not a sitemap at all.
		switch strings.ToLower(doc.XMLName.Local) {
		case "sitemapindex":
			return Sitemap{Kind: SitemapIndex}, nil
		case "urlset":
			return Sitemap{Kind: SitemapURLSet}, nil
		default:
			return Sitemap{}, fmt.Errorf("%w: root element is <%s>", ErrNotASitemap, doc.XMLName.Local)
		}
	}

	for _, n := range nodes {
		loc := field.Norm(n.Loc)
		if loc == "" {
			continue
		}
		if len(out.Entries) >= MaxSitemapEntries {
			out.Truncated = true
			break
		}
		out.Entries = append(out.Entries, SitemapEntry{Loc: loc, LastMod: parseSitemapTime(n.LastMod)})
	}
	return out, nil
}

// parseSitemapTime parses a W3C Datetime, returning the zero time for anything
// it cannot read.
func parseSitemapTime(s string) time.Time {
	s = field.Norm(s)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range sitemapTimeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}
