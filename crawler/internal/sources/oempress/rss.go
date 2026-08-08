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

// MaxIndexBytes bounds a discovery document — an RSS feed or a sitemap. The
// largest in scope is Siemens Energy's 124 KB urlset; the cap is applied to
// the reader, not after decoding, because encoding/xml allocates as it goes.
const MaxIndexBytes = 8 << 20

// MaxIndexEntries bounds how many entries one document yields. The largest in
// scope lists 967 URLs; anything past this is not a press index.
const MaxIndexEntries = 20_000

// ErrNotAFeed is returned when a document said to be RSS has some other root
// element. It exists so a feed URL that starts serving an HTML error page
// fails loudly instead of decoding to zero items and looking like a quiet
// week at the press office.
var ErrNotAFeed = errors.New("oempress: document is not an RSS feed")

// RSSItem is one <item> from an RSS 2.0 feed, undecoded strings as published.
type RSSItem struct {
	Title       string `xml:"title"`
	Link        string `xml:"link"`
	Description string `xml:"description"`
	PubDate     string `xml:"pubDate"`
	GUID        string `xml:"guid"`
}

// rssDoc is the subset of RSS 2.0 this package reads.
type rssDoc struct {
	XMLName xml.Name
	Channel struct {
		Items []RSSItem `xml:"item"`
	} `xml:"channel"`
}

// ParseRSS decodes an RSS 2.0 feed into its items, in document order. Items
// with an empty <link> are dropped rather than emitted: a fetch job with no
// URL is a job that can only fail.
func ParseRSS(r io.Reader) ([]RSSItem, error) {
	var doc rssDoc
	dec := xml.NewDecoder(io.LimitReader(r, MaxIndexBytes))
	// Live feeds declare UTF-8 and are, but a stray non-UTF-8 byte must not
	// panic the decoder.
	dec.Strict = false
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("oempress: decode rss: %w", err)
	}
	if !strings.EqualFold(doc.XMLName.Local, "rss") {
		return nil, fmt.Errorf("%w: root element is <%s>", ErrNotAFeed, doc.XMLName.Local)
	}
	items := doc.Channel.Items
	if len(items) > MaxIndexEntries {
		items = items[:MaxIndexEntries]
	}
	out := make([]RSSItem, 0, len(items))
	for _, it := range items {
		if field.Norm(it.Link) == "" {
			continue
		}
		out = append(out, it)
	}
	return out, nil
}

// rssTimeLayouts are the pubDate shapes RSS 2.0 permits (RFC 822 with two- or
// four-digit years) plus the RFC 1123 forms feeds actually serve.
var rssTimeLayouts = []string{
	time.RFC1123Z,
	time.RFC1123,
	time.RFC822Z,
	time.RFC822,
	"Mon, 2 Jan 2006 15:04:05 -0700",
	"Mon, 2 Jan 2006 15:04:05 MST",
	"2 Jan 2006 15:04:05 -0700",
}

// ParseRSSTime parses a pubDate, returning the zero time for anything
// unreadable — an undated item is data, not an error.
//
// Whitespace is normalised first because GE Vernova's Drupal emits a literal
// newline inside the value ("Tue, 04 Aug 2026 07:30:21\n +0000", observed
// 2026-08-08), which every stock layout refuses.
func ParseRSSTime(s string) time.Time {
	s = field.Norm(s)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range rssTimeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}
