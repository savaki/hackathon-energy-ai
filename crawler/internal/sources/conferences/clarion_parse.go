package conferences

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/parse/field"
	"github.com/matt/energy-crawler/internal/parse/jsonld"
)

// schema.org types the Clarion sites publish. Session pages declare
// EducationEvent rather than plain Event, which an exact "Event" match would
// miss entirely; all three are accepted.
const (
	typePerson         = "Person"
	typeEvent          = "Event"
	typeEducationEvent = "EducationEvent"
	typeBusinessEvent  = "BusinessEvent"
)

// ErrNoRecognisedJSONLD is returned when a page carries JSON-LD but none of it
// is a Person or an Event.
//
// It is distinct from jsonld.ErrNoBlocks on purpose. "This page has no
// structured data" describes the section index pages the sitemap also lists and
// is expected; "this page has structured data and we no longer recognise any of
// it" is a publisher regression that would otherwise show up only as a record
// count quietly falling to zero.
var ErrNoRecognisedJSONLD = errors.New("conferences: page carries JSON-LD but no Person or Event block")

// ClarionPage is what one speaker or session page yielded.
type ClarionPage struct {
	// Speakers are the Person blocks found, one per speaker page in practice.
	Speakers []SpeakerRecord
	// Sessions are the Event blocks found.
	Sessions []SessionRecord
	// Blocks is how many JSON-LD blocks the page carried, recognised or not.
	Blocks int
	// UnresolvedPerformers counts performers a session page listed that
	// published no URL, and which therefore cannot be given an identifier that
	// joins to a speaker record. Surfaced rather than silently dropped.
	UnresolvedPerformers int
	// Errors are per-block decode failures. A malformed block does not lose the
	// others; these are logged so a publisher regression is visible.
	Errors []error
}

// ClarionPageOptions carries what the record builders need beyond the bytes.
type ClarionPageOptions struct {
	// Site identifies the event this page belongs to.
	Site ClarionSite
	// PageURL is the page's own URL, used for the natural key and as the
	// record's ProfileURL or URL.
	PageURL string
	// LastMod is the <lastmod> the sitemap published for this URL. It is the
	// publisher's own timestamp and becomes ObservedAt.
	LastMod time.Time
}

// ParseClarionPage extracts the speaker and session records from one page.
//
// Clarion publishes one schema.org block per page: a Person on a speaker page,
// an EducationEvent on a session page. Reading the JSON-LD rather than the
// rendered markup is what makes this robust — the visible layout changes every
// season and the structured data does not.
//
// It returns [ErrNoRecognisedJSONLD] when a page has blocks but none are
// recognised, and jsonld.ErrNoBlocks when the page carries none at all.
func ParseClarionPage(body []byte, opt ClarionPageOptions) (ClarionPage, error) {
	blocks, err := jsonld.ExtractBlocks(bytes.NewReader(body))
	if err != nil {
		return ClarionPage{}, fmt.Errorf("conferences: %s: %w", opt.PageURL, err)
	}
	out := ClarionPage{Blocks: len(blocks), Errors: jsonld.Errors(blocks)}
	if len(blocks) == 0 {
		return out, fmt.Errorf("conferences: %s: %w", opt.PageURL, jsonld.ErrNoBlocks)
	}

	var objs []jsonld.Object
	for _, b := range blocks {
		objs = append(objs, b.Objects...)
	}
	for _, o := range objs {
		switch {
		case o.HasType(typePerson):
			out.Speakers = append(out.Speakers, speakerFromJSONLD(o, opt))
		case o.HasType(typeEducationEvent), o.HasType(typeEvent), o.HasType(typeBusinessEvent):
			sess, unresolved := sessionFromJSONLD(o, opt)
			out.Sessions = append(out.Sessions, sess)
			out.UnresolvedPerformers += unresolved
		}
	}
	if len(out.Speakers) == 0 && len(out.Sessions) == 0 {
		return out, fmt.Errorf("conferences: %s: %w (types present: %v)",
			opt.PageURL, ErrNoRecognisedJSONLD, jsonld.Types(objs))
	}
	return out, nil
}

// speakerFromJSONLD builds a speaker row from a schema.org Person.
//
// Company comes from worksFor.name, which is where these sites put it;
// jsonld.PersonFrom already falls back from "affiliation" to it and flattens
// the string-or-object-or-single-element-array union all three of which occur.
//
// LinkedIn comes from sameAs, which is present on roughly 38% of speakers.
// sameAs legitimately carries non-LinkedIn profiles too, so every entry is
// filtered through [NormaliseLinkedIn] and the first LinkedIn URL wins; a page
// whose sameAs holds only a Twitter handle yields an empty LinkedInURL rather
// than a mislabelled one.
func speakerFromJSONLD(o jsonld.Object, opt ClarionPageOptions) SpeakerRecord {
	p := jsonld.PersonFrom(o)
	rec := SpeakerRecord{
		Publisher:  opt.Site.Publisher(),
		EventSlug:  opt.Site.Slug,
		SpeakerID:  pagePathID(opt.PageURL),
		Name:       field.Norm(p.Name),
		JobTitle:   field.Norm(p.JobTitle),
		Company:    field.Norm(p.Affiliation),
		Bio:        StripHTML(p.Description),
		AvatarURL:  o.String("image"),
		ProfileURL: opt.PageURL,
		UpdatedAt:  opt.LastMod,
	}
	for _, s := range p.SameAs {
		if li := NormaliseLinkedIn(s); li != "" {
			rec.LinkedInURL = li
			break
		}
	}
	return rec
}

// sessionFromJSONLD builds a session row from a schema.org Event, and reports
// how many listed performers could not be given a joinable identifier.
//
// In practice SpeakerIDs comes back empty: every session page observed
// publishes "performer": [] — an empty array, not a missing key — so the
// session side carries no speaker link at all and the join has to run from the
// speaker side. Emitting an empty list rather than inventing performers is what
// keeps SpeakerCount == 0 meaning "the publisher listed none".
//
// When a performer IS published, its identifier is derived from its URL exactly
// as [speakerFromJSONLD] derives a speaker's, so the two sides can actually
// join. The performer's *name* is deliberately not used: a name is not unique,
// it cannot match a page-path speaker id, and populating a field called
// SpeakerIDs with values that can never join would be worse than leaving it
// empty — it would look like a working link.
func sessionFromJSONLD(o jsonld.Object, opt ClarionPageOptions) (SessionRecord, int) {
	e := jsonld.EventFrom(o)
	title := field.Norm(e.Name)
	abstract := StripHTML(e.Description)
	rec := SessionRecord{
		Publisher: opt.Site.Publisher(),
		EventSlug: opt.Site.Slug,
		SessionID: pagePathID(opt.PageURL),
		Title:     title,
		Abstract:  abstract,
		// These carry an explicit Z offset, so they are true instants — unlike
		// the Gastech agenda, which publishes zone-less wall clock.
		StartsAt:    parseISOTime(e.StartDate),
		EndsAt:      parseISOTime(e.EndDate),
		TimeBasis:   TimeBasisUTC,
		Room:        field.Norm(e.LocationName),
		SessionType: firstType(o),
		URL:         opt.PageURL,
		UpdatedAt:   opt.LastMod,
	}
	rec.Tracks = clarionTracks(o)
	rec.TopicSignals = DeriveTopicSignals(append([]string{title, abstract}, rec.Tracks...)...)
	unresolved := 0
	for _, p := range e.Performers {
		if id := pagePathID(p.URL); id != "" {
			rec.SpeakerIDs = append(rec.SpeakerIDs, id)
			continue
		}
		unresolved++
	}
	// The count is what the publisher listed; SpeakerIDs is the subset that can
	// be keyed. Equal in every case observed, and a difference is a fact worth
	// being able to see rather than one to smooth over.
	rec.SpeakerCount = len(e.Performers)
	return rec, unresolved
}

// clarionTracks reads whatever track vocabulary the page publishes. schema.org
// has no "track", so publishers use "about" or "keywords"; neither was present
// on the pages sampled, and both are read so that a publisher turning one on is
// picked up without a code change.
func clarionTracks(o jsonld.Object) []string {
	var out []string
	out = append(out, o.Strings("keywords")...)
	for _, a := range o.Objects("about") {
		if n := a.String("name"); n != "" {
			out = append(out, n)
		}
	}
	out = append(out, o.Strings("about")...)
	slices.Sort(out)
	return slices.Compact(out)
}

// firstType returns the object's first @type, which for these pages is the
// schema.org event subtype ("EducationEvent") and is worth keeping: it is the
// only thing distinguishing a conference session from a social event on these
// sites.
func firstType(o jsonld.Object) string {
	if t := o.Type(); len(t) > 0 {
		return t[0]
	}
	return ""
}

// isoTimeLayouts are the formats these pages use. Observed live:
// "2026-01-20T15:15:00Z".
var isoTimeLayouts = []string{
	time.RFC3339,
	"2006-01-02T15:04:05",
	"2006-01-02T15:04",
	"2006-01-02",
}

// parseISOTime parses a schema.org date-time, returning the zero time for an
// absent or unreadable value. A session with no published time is missing data,
// not a broken page.
func parseISOTime(s string) time.Time {
	s = field.Norm(s)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range isoTimeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

// pagePathID reduces a page URL to a stable per-site identifier.
//
// The path is used rather than the person's name because a name is not unique
// and because a publisher fixing a typo in a name would otherwise mint a second
// record for the same person. The path is what the publisher's own permalink
// is built from and is the closest thing to an id these pages have.
func pagePathID(pageURL string) string {
	u, err := url.Parse(strings.TrimSpace(pageURL))
	if err != nil {
		return field.Norm(pageURL)
	}
	return strings.Trim(u.EscapedPath(), "/")
}
