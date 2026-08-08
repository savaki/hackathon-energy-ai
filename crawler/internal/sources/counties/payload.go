package counties

import "time"

// Source is the [core.Envelope] Source value for every dataset in this
// package.
const Source = "counties"

// SchemaVersion is the payload schema version stamped on every envelope unless
// the config overrides it.
const SchemaVersion = 1

// Dataset names.
const (
	// DatasetAgendaEvent holds one row per meeting.
	DatasetAgendaEvent = "agenda_event"
	// DatasetAgendaItem holds one row per agenda item within a meeting.
	DatasetAgendaItem = "agenda_item"
)

// AgendaEvent is one meeting of a governing body. It is the payload of the
// counties/agenda_event dataset.
//
// Natural key: (Client, EventID).
type AgendaEvent struct {
	// Client is the Legistar client slug, e.g. "harriscountytx". It is part of
	// the natural key because EventID is only unique within a client.
	Client string `json:"client"`
	// ClientName, Jurisdiction and State come from the catalog, not the API:
	// the API knows only its own slug.
	ClientName   string       `json:"client_name,omitempty"`
	Jurisdiction Jurisdiction `json:"jurisdiction,omitempty"`
	State        string       `json:"state,omitempty"`

	// EventID is the API's EventId.
	EventID int `json:"event_id"`
	// BodyID and BodyName identify which body meets, from EventBodyId and
	// EventBodyName. PrimaryBody is derived: true when BodyID equals the
	// catalog's primary legislative body for this client, so a consumer can
	// select commissioners-court meetings without carrying the catalog.
	BodyID      int    `json:"body_id"`
	BodyName    string `json:"body_name,omitempty"`
	PrimaryBody bool   `json:"primary_body"`

	// MeetingDate is EventDate reduced to its date part, as YYYY-MM-DD, and
	// MeetingTime is EventTime verbatim ("10:00 AM"). They are kept as the
	// source's local wall-clock strings rather than welded into a time.Time:
	// the API publishes no timezone, and a fabricated instant would compare
	// wrongly against everything real.
	MeetingDate string `json:"meeting_date"`
	MeetingTime string `json:"meeting_time,omitempty"`
	// Location is the meeting place as published.
	Location string `json:"location,omitempty"`

	// AgendaStatus and MinutesStatus are the publication states, e.g.
	// "Final" / "Closed" / "Draft".
	AgendaStatus  string `json:"agenda_status,omitempty"`
	MinutesStatus string `json:"minutes_status,omitempty"`

	// AgendaFileURL and MinutesFileURL are the published PDF URLs.
	AgendaFileURL  string `json:"agenda_file_url,omitempty"`
	MinutesFileURL string `json:"minutes_file_url,omitempty"`
	// InSiteURL is the human-facing meeting page.
	InSiteURL string `json:"insite_url,omitempty"`

	// AgendaPublishedAt is EventAgendaLastPublishedUTC — when the agenda PDF
	// last changed. Zero when no agenda has been published yet.
	AgendaPublishedAt time.Time `json:"agenda_published_at"`
	// LastModifiedAt is EventLastModifiedUtc, the source's own change stamp,
	// and is what the envelope's ObservedAt is set from.
	LastModifiedAt time.Time `json:"last_modified_at"`
}

// AgendaItem is one item on a meeting's agenda. It is the payload of the
// counties/agenda_item dataset.
//
// Natural key: (Client, EventID, EventItemID).
type AgendaItem struct {
	// Client and EventID join to [AgendaEvent].
	Client  string `json:"client"`
	EventID int    `json:"event_id"`
	// EventItemID is the API's EventItemId.
	EventItemID int `json:"event_item_id"`

	// AgendaSequence is the item's position on the agenda; AgendaNumber is the
	// printed number ("10."), which procedural items lack.
	AgendaSequence int    `json:"agenda_sequence,omitempty"`
	AgendaNumber   string `json:"agenda_number,omitempty"`

	// Title is EventItemTitle — the full request text, which for a
	// commissioners court is a dense sentence naming parties, parcels, dollar
	// amounts and precincts. Procedural rows ("Pledges of Allegiance") have
	// short ones; a few rows have none at all and are kept, because an item
	// with an id is an item.
	Title string `json:"title,omitempty"`
	// AgendaNote and MinutesNote are the clerk's annotations, present only
	// because the fetch asks for them (AgendaNote=1&MinutesNote=1).
	AgendaNote  string `json:"agenda_note,omitempty"`
	MinutesNote string `json:"minutes_note,omitempty"`

	// Matter fields link the item to the legislative file behind it. Zero /
	// empty on procedural items, which carry no matter at all.
	MatterID int `json:"matter_id,omitempty"`
	// MatterFile is the docket-style file number, e.g. "25-3593".
	MatterFile   string `json:"matter_file,omitempty"`
	MatterName   string `json:"matter_name,omitempty"`
	MatterType   string `json:"matter_type,omitempty"`
	MatterStatus string `json:"matter_status,omitempty"`

	// ActionName and PassedFlagName record what the body did, once minutes
	// exist ("Adopted", "Pass"). Empty before the meeting happens.
	ActionName     string `json:"action_name,omitempty"`
	PassedFlagName string `json:"passed_flag_name,omitempty"`
	// Consent reports whether the item sat on the consent agenda.
	Consent bool `json:"consent"`

	// BodyName, MeetingDate and AgendaFileURL are denormalised from the
	// meeting so an item row is readable — and citable — without a join.
	BodyName      string `json:"body_name,omitempty"`
	MeetingDate   string `json:"meeting_date,omitempty"`
	AgendaFileURL string `json:"agenda_file_url,omitempty"`

	// EnergySignals is DERIVED — a keyword match over Title, the notes and the
	// matter name. See [DeriveEnergySignals].
	EnergySignals EnergySignals `json:"energy_signals"`

	// LastModifiedAt is EventItemLastModifiedUtc, and is what the envelope's
	// ObservedAt is set from.
	LastModifiedAt time.Time `json:"last_modified_at"`
}
