package conferences

import "time"

// SchemaVersion is the payload schema version stamped on every envelope this
// package emits unless a crawler config overrides it.
const SchemaVersion = 1

// TimeBasis says how the times on a [SessionRecord] should be read.
//
// It exists because the two publishers in this package genuinely differ, and
// papering over that would be a lie in the data. Clarion publishes real
// instants; Gastech publishes zone-less local wall-clock strings and does not
// publish the venue's timezone anywhere in the payload. Both end up in a
// time.Time, so without this field a consumer would silently compare a
// wall-clock 09:00 in Milan against a true 09:00Z.
type TimeBasis string

const (
	// TimeBasisUTC means StartsAt and EndsAt are true instants, converted to
	// UTC from a value that carried its own offset.
	TimeBasisUTC TimeBasis = "utc"
	// TimeBasisLocalWallClock means the publisher gave a zone-less local
	// wall-clock time and did not say which zone. The value is that wall clock
	// stored with a UTC label — correct as "what the programme says", wrong as
	// an instant. Do not compare it across events or convert it.
	TimeBasisLocalWallClock TimeBasis = "local-wall-clock"
)

// EventRecord is one conference edition. It is the payload of the
// conferences/event dataset.
//
// Natural key: (Publisher, Slug).
type EventRecord struct {
	// Publisher is the family the event belongs to, e.g. "gastech" or
	// "clarion". It is part of the natural key because slugs are only unique
	// within a publisher.
	Publisher string `json:"publisher"`
	// Slug is the publisher's own identifier for the edition, e.g.
	// "gastech-2026" or "powergen".
	Slug string `json:"slug"`
	// EventID is the publisher's internal numeric id where one exists. Gastech
	// serves it as eventId; Clarion has none.
	EventID string `json:"event_id,omitempty"`
	// Name is the human name of the edition.
	Name string `json:"name"`
	// Organiser is the company running it.
	Organiser string `json:"organiser,omitempty"`
	// Venue, City and Country locate it. The Gastech API publishes none of
	// these, so they come from configuration and are empty unless configured;
	// they are never guessed from the slug.
	Venue   string `json:"venue,omitempty"`
	City    string `json:"city,omitempty"`
	Country string `json:"country,omitempty"`

	// StartsAt and EndsAt bound the programme. For Gastech they are derived
	// from the earliest and latest session times in the agenda — the API
	// publishes no event-level dates — and therefore share the session
	// TimeBasis. Zero when no session carried a usable time.
	StartsAt  time.Time `json:"starts_at"`
	EndsAt    time.Time `json:"ends_at"`
	TimeBasis TimeBasis `json:"time_basis,omitempty"`

	// SessionCount and SpeakerCount are counts over this artifact, and
	// SpeakerCount counts distinct people, not appearances.
	SessionCount int `json:"session_count"`
	SpeakerCount int `json:"speaker_count"`
	// Rooms are the distinct room or theatre names seen, sorted.
	Rooms []string `json:"rooms,omitempty"`
	// Tracks are the distinct session categories seen, sorted.
	Tracks []string `json:"tracks,omitempty"`

	// URL is the page or endpoint the edition was read from.
	URL string `json:"url,omitempty"`
	// DatesDerived records that StartsAt and EndsAt were computed from the
	// sessions rather than published as event dates.
	DatesDerived bool `json:"dates_derived"`
}

// SessionRecord is one session, talk or panel. It is the payload of the
// conferences/session dataset.
//
// Natural key: (Publisher, EventSlug, SessionID).
type SessionRecord struct {
	// Publisher and EventSlug identify the edition this session belongs to and
	// join to [EventRecord].
	Publisher string `json:"publisher"`
	EventSlug string `json:"event_slug"`
	// SessionID is the publisher's identifier. Gastech serves publishedSessionId;
	// Clarion has no id, so the URL path is used.
	SessionID string `json:"session_id"`

	// Title is the session title.
	Title string `json:"title"`
	// Abstract is the published description with HTML stripped. The Gastech
	// API serves it as HTML.
	Abstract string `json:"abstract,omitempty"`

	// StartsAt and EndsAt are the scheduled times. Read TimeBasis before
	// treating them as instants.
	StartsAt  time.Time `json:"starts_at"`
	EndsAt    time.Time `json:"ends_at"`
	TimeBasis TimeBasis `json:"time_basis"`

	// Room is the room, theatre or stage.
	Room string `json:"room,omitempty"`
	// SessionType is the publisher's own type, e.g. "Strategic Conference" or
	// schema.org's "EducationEvent".
	SessionType string `json:"session_type,omitempty"`
	// Tracks are the session's categories, sorted and de-duplicated.
	Tracks []string `json:"tracks,omitempty"`

	// TopicSignals is DERIVED — a keyword match over Title, Abstract and
	// Tracks. See [DeriveTopicSignals].
	TopicSignals TopicSignals `json:"topic_signals"`

	// SpeakerIDs are the speakers appearing in this session, in published
	// order. Empty for Clarion, whose session pages publish an empty
	// "performer" array on every page observed — the join has to run from the
	// speaker side there.
	SpeakerIDs []string `json:"speaker_ids,omitempty"`
	// SpeakerCount is how many speakers the publisher listed for this session,
	// carried explicitly so a consumer can distinguish "no speakers listed"
	// from "speakers not published".
	//
	// It equals len(SpeakerIDs) in every case observed. It can exceed it only
	// when a publisher lists a performer with no URL to key them by, which is
	// a fact worth being able to see rather than one to smooth over.
	SpeakerCount int `json:"speaker_count"`

	// URL is the session's own page where the publisher has one.
	URL string `json:"url,omitempty"`
	// UpdatedAt is the publisher's own last-modified time for this session,
	// and is what ObservedAt is set from. Zero when the publisher serves none.
	UpdatedAt time.Time `json:"updated_at"`
}

// SpeakerAppearance links a speaker to one session they appear in.
type SpeakerAppearance struct {
	// SessionID joins to [SessionRecord.SessionID].
	SessionID string `json:"session_id"`
	// Title and StartsAt are denormalised so a speaker row is readable without
	// a join. StartsAt shares the session's TimeBasis.
	Title    string    `json:"title,omitempty"`
	StartsAt time.Time `json:"starts_at"`
	// Room is the room the session runs in.
	Room string `json:"room,omitempty"`
	// Moderator reports whether this person moderates this session rather than
	// speaking at it. It is per-appearance, not per-person: the same individual
	// moderates one panel and speaks on another.
	Moderator bool `json:"moderator"`
}

// SpeakerRecord is one person at one event, with the sessions they appear in.
// It is the payload of the conferences/speaker dataset.
//
// Natural key: (Publisher, EventSlug, SpeakerID).
//
// # This is personal data
//
// Name, JobTitle, Company, Bio, AvatarURL and LinkedInURL identify and describe
// a real individual. The envelope's SourceURL and FetchedAt are mandatory on
// every row precisely so this record can always say where it came from; see the
// package documentation for the legitimate-interest reasoning.
//
// Contact fields are deliberately absent. The Gastech API returns email, phone,
// mobile, fax, poBox, street, city, state and postCode keys on every speaker,
// and every one was null in 100% of the 1,647 rows measured across five events
// on 2026-08-06. Emitting always-null columns would imply a contactability the
// source does not offer.
type SpeakerRecord struct {
	// Publisher and EventSlug identify the edition, and join to [EventRecord].
	Publisher string `json:"publisher"`
	EventSlug string `json:"event_slug"`
	// SpeakerID is the publisher's stable identifier for the person within the
	// event. Gastech serves apiId, which is stable across the sessions one
	// person appears in — unlike the per-appearance "id". Clarion has none, so
	// the speaker page's URL path is used.
	SpeakerID string `json:"speaker_id"`

	// Name is the full published name. FirstName and LastName are the
	// publisher's own split where it provides one; they are never derived by
	// splitting Name, because that is wrong for most of the world.
	Name      string `json:"name"`
	FirstName string `json:"first_name,omitempty"`
	LastName  string `json:"last_name,omitempty"`
	// Salutation is the published honorific ("Dr", "Ms"), which is often
	// already inside Name as well.
	Salutation string `json:"salutation,omitempty"`

	// JobTitle and Company are the affiliation as published.
	JobTitle string `json:"job_title,omitempty"`
	Company  string `json:"company,omitempty"`
	// Country is the person's published country; CompanyCountry is the
	// employer's. They are different fields in the source and differ in the
	// data, so they are not merged.
	Country        string `json:"country,omitempty"`
	CompanyCountry string `json:"company_country,omitempty"`

	// Bio is the published biography with HTML stripped.
	Bio string `json:"bio,omitempty"`
	// AvatarURL and CompanyLogoURL are published image URLs.
	AvatarURL      string `json:"avatar_url,omitempty"`
	CompanyLogoURL string `json:"company_logo_url,omitempty"`
	// LinkedInURL is the person's LinkedIn profile where the publisher printed
	// one, normalised by [NormaliseLinkedIn]. Empty when absent, which is the
	// majority case.
	LinkedInURL string `json:"linkedin_url,omitempty"`
	// ProfileURL is the speaker's page on the publisher's own site.
	ProfileURL string `json:"profile_url,omitempty"`

	// Sessions are the appearances this person makes at this event, ordered by
	// start time then session id. Empty for Clarion, whose speaker pages do not
	// list sessions and whose session pages publish no performers.
	Sessions []SpeakerAppearance `json:"sessions,omitempty"`
	// SessionCount is len(Sessions).
	SessionCount int `json:"session_count"`
	// Moderator reports whether the person moderates at least one session.
	Moderator bool `json:"moderator"`

	// UpdatedAt is the latest publisher last-modified time across the pages
	// this person was read from, and is what ObservedAt is set from.
	UpdatedAt time.Time `json:"updated_at"`
}
