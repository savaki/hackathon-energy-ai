package oempress

import (
	"bytes"
	"fmt"
	"html"
	"regexp"
	"strings"
	"time"

	xhtml "golang.org/x/net/html"

	"github.com/matt/energy-crawler/internal/parse/field"
	"github.com/matt/energy-crawler/internal/parse/jsonld"
)

// tagPattern matches an HTML tag. Deks and short rich-text fields are
// publisher-authored rich text, not documents that need a real parser: a tag
// strip plus entity decoding is the right amount of machinery for them. Whole
// pages go through [ClassTexts], which does use a real parser.
var tagPattern = regexp.MustCompile(`(?s)<[^>]*>`)

// whitespaceRun collapses the runs a tag strip leaves behind.
var whitespaceRun = regexp.MustCompile(`\s+`)

// StripHTML turns publisher rich text into plain text: tags become spaces (not
// nothing, or "Line1<br>Line2" welds into "Line1Line2"), entities are decoded,
// and whitespace is collapsed.
func StripHTML(s string) string {
	if s == "" {
		return ""
	}
	s = tagPattern.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	// Non-breaking and narrow spaces survive entity decoding as non-ASCII
	// runes and would defeat the \s+ collapse and \b boundaries alike.
	s = strings.NewReplacer(" ", " ", " ", " ", " ", " ").Replace(s)
	return strings.TrimSpace(whitespaceRun.ReplaceAllString(s, " "))
}

// ClassTexts parses a whole HTML page and returns the plain text of every
// element whose class attribute contains the include token, in document order,
// skipping any element with an ancestor (or itself) carrying an exclude token.
//
// This is how both adapters find the press-release prose: GE Vernova wraps it
// in "article-text-content" and Siemens Energy in "aem-richtext" (excluding
// the "aem-boilerplate-text" About-the-company block). A real HTML parser is
// used rather than a regex over div tags because both CMSes nest divs — and GE
// Vernova's Drupal even embeds a nested <html><body> fragment inside the
// article — and a depth-counting regex is exactly the bug farm that invites.
func ClassTexts(page []byte, include string, exclude ...string) ([]string, error) {
	root, err := xhtml.Parse(bytes.NewReader(page))
	if err != nil {
		return nil, fmt.Errorf("oempress: parse html: %w", err)
	}
	var out []string
	var walk func(n *xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode {
			for _, ex := range exclude {
				if hasClassToken(n, ex) {
					return
				}
			}
			if hasClassToken(n, include) {
				if t := elementText(n, exclude); t != "" {
					out = append(out, t)
				}
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return out, nil
}

// hasClassToken reports whether an element's class attribute contains the
// given token as a whole class name. Substring matching would make
// "boilerplate-text" match "aem-boilerplate-text__richtext", which is a
// different class.
func hasClassToken(n *xhtml.Node, token string) bool {
	for _, a := range n.Attr {
		if a.Key != "class" {
			continue
		}
		for _, c := range strings.Fields(a.Val) {
			if c == token {
				return true
			}
		}
	}
	return false
}

// elementText collects the text of a subtree, skipping script and style
// elements and any descendant carrying an exclude token. Text nodes are joined
// with spaces and whitespace is collapsed, so markup structure never welds two
// words together.
func elementText(root *xhtml.Node, exclude []string) string {
	var b strings.Builder
	var walk func(n *xhtml.Node)
	walk = func(n *xhtml.Node) {
		switch n.Type {
		case xhtml.TextNode:
			b.WriteString(n.Data)
			b.WriteByte(' ')
			return
		case xhtml.ElementNode:
			switch n.Data {
			case "script", "style", "noscript", "template":
				return
			}
			for _, ex := range exclude {
				if hasClassToken(n, ex) {
					return
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	s := strings.NewReplacer(" ", " ", " ", " ", " ", " ").Replace(b.String())
	return strings.TrimSpace(whitespaceRun.ReplaceAllString(s, " "))
}

// NewsArticleMeta is the structured header both publishers embed as a JSON-LD
// NewsArticle block: the headline and dates that would otherwise have to be
// scraped out of theme-specific markup.
type NewsArticleMeta struct {
	// Headline is the published headline.
	Headline string
	// Description is the publisher's summary, as published (may carry HTML —
	// Siemens Energy serves it as a <p> fragment). Callers strip it.
	Description string
	// Location is locationCreated.name, the structural dateline.
	Location string
	// PublishedAt and ModifiedAt are datePublished and dateModified, zero
	// when absent or unreadable.
	PublishedAt time.Time
	ModifiedAt  time.Time
}

// ExtractNewsArticle returns the first JSON-LD NewsArticle on the page.
//
// found is false when the page carries JSON-LD but no NewsArticle, or no
// JSON-LD at all — a section index or landing page, which discovery documents
// do list. Broken JSON-LD is an error: "there is none" and "there was some and
// it was broken" are different facts, and the second is a publisher regression
// worth alerting on.
func ExtractNewsArticle(page []byte) (meta NewsArticleMeta, found bool, err error) {
	obj, ok, err := jsonld.ExtractOne(bytes.NewReader(page), "NewsArticle")
	if err != nil {
		if err == jsonld.ErrNoBlocks {
			return NewsArticleMeta{}, false, nil
		}
		return NewsArticleMeta{}, false, err
	}
	if !ok {
		return NewsArticleMeta{}, false, nil
	}
	meta = NewsArticleMeta{
		Headline:    field.Norm(obj.String("headline")),
		Description: obj.String("description"),
		PublishedAt: parseArticleTime(obj.String("datePublished")),
		ModifiedAt:  parseArticleTime(obj.String("dateModified")),
	}
	if loc, ok := obj.Object("locationCreated"); ok {
		meta.Location = field.Norm(loc.String("name"))
	}
	return meta, true, nil
}

// articleTimeLayouts are the datePublished shapes observed live on 2026-08-08:
// GE Vernova prints an RFC 3339 offset without the colon
// ("2026-07-20T03:50:17-0400"), Siemens Energy prints a true RFC 3339 Zulu
// time ("2026-06-30T00:00:00Z"). Date-only is tolerated because schema.org
// permits it.
var articleTimeLayouts = []string{
	time.RFC3339,
	"2006-01-02T15:04:05-0700",
	"2006-01-02T15:04:05",
	"2006-01-02",
}

// parseArticleTime parses a JSON-LD timestamp, returning the zero time for
// anything unreadable — an absent date is data, not an error.
func parseArticleTime(s string) time.Time {
	s = field.Norm(s)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range articleTimeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}
