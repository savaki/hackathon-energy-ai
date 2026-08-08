package oempress

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// ErrNotAURLSet is returned when a document said to be a sitemap urlset is
// something else — including a <sitemapindex>, which is a real sitemap but the
// wrong one: an adapter configured to read a urlset that finds an index has
// been pointed one level too high, and silently reading zero press URLs out of
// it would look like a publisher that stopped publishing.
var ErrNotAURLSet = errors.New("oempress: document is not a sitemap urlset")

// SitemapURL is one <url> entry from a urlset.
type SitemapURL struct {
	// Loc is the absolute page URL.
	Loc string
	// LastMod is the publisher's own last-modified time, or zero when none
	// was published. Siemens Energy publishes none (verified 2026-08-08),
	// which is why discovery there leans on seen-URL dedupe rather than
	// modification dates.
	LastMod time.Time
}

// urlsetDoc decodes a <urlset>. Matching is on local names with the namespace
// ignored, because namespaces are declared inconsistently in the wild.
type urlsetDoc struct {
	XMLName xml.Name
	URLs    []struct {
		Loc     string `xml:"loc"`
		LastMod string `xml:"lastmod"`
	} `xml:"url"`
}

// ParseURLSet decodes a sitemap urlset. Entries with an empty <loc> are
// dropped; an unparseable <lastmod> drops to the zero time rather than failing
// the document, because losing hundreds of good URLs to one malformed date
// would be the wrong trade.
func ParseURLSet(r io.Reader) ([]SitemapURL, error) {
	var doc urlsetDoc
	dec := xml.NewDecoder(io.LimitReader(r, MaxIndexBytes))
	dec.Strict = false
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("oempress: decode sitemap: %w", err)
	}
	if !strings.EqualFold(doc.XMLName.Local, "urlset") {
		return nil, fmt.Errorf("%w: root element is <%s>", ErrNotAURLSet, doc.XMLName.Local)
	}
	out := make([]SitemapURL, 0, len(doc.URLs))
	for _, u := range doc.URLs {
		loc := field.Norm(u.Loc)
		if loc == "" {
			continue
		}
		if len(out) >= MaxIndexEntries {
			break
		}
		out = append(out, SitemapURL{Loc: loc, LastMod: parseSitemapTime(u.LastMod)})
	}
	return out, nil
}

// sitemapTimeLayouts are the W3C Datetime forms the sitemaps protocol permits.
var sitemapTimeLayouts = []string{
	time.RFC3339,
	"2006-01-02T15:04:05",
	"2006-01-02T15:04Z07:00",
	"2006-01-02",
	"2006-01",
	"2006",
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
