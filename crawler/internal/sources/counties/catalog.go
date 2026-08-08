package counties

// VerificationDate is when every live claim in this file was last confirmed by
// direct fetch. These are perishable facts: Legistar clients appear, go stale
// and disappear as governments migrate agenda platforms, so a claim without a
// date is not a claim.
const VerificationDate = "2026-08-08"

// Jurisdiction classifies what kind of government a catalog client is. Counties
// are the headline — commissioners' court agendas are where data-center land
// deals surface first — but large city councils run the same platform and
// carry the same signal, so they share the catalog rather than a second one.
type Jurisdiction string

const (
	// JurisdictionCounty is a county commissioners' court.
	JurisdictionCounty Jurisdiction = "county"
	// JurisdictionCity is a city council.
	JurisdictionCity Jurisdiction = "city"
)

// Client is one Legistar Web API client the crawler covers. Adding a
// government is one literal in [DefaultCatalog] — the crawler derives every
// URL from the slug and nothing else is code.
type Client struct {
	// Slug is the client identifier in the API path, e.g. "harriscountytx" in
	// /v1/harriscountytx/Events. Required, and part of every natural key this
	// package emits, because EventId is only unique within a client.
	Slug string `json:"slug"`
	// Name is the human name of the government.
	Name string `json:"name"`
	// Jurisdiction says whether this is a county or a city.
	Jurisdiction Jurisdiction `json:"jurisdiction"`
	// State is the two-letter state code.
	State string `json:"state"`
	// PrimaryBodyID and PrimaryBodyName identify the government's primary
	// legislative body — the commissioners court or city council — as the API
	// reports it (BodyTypeName "Primary Legislative Body"). Events are NOT
	// filtered to this body: committee agendas carry signal too. The id exists
	// so [AgendaEvent.PrimaryBody] can be stamped without a Bodies request per
	// run.
	PrimaryBodyID   int    `json:"primary_body_id"`
	PrimaryBodyName string `json:"primary_body_name"`
	// Verified is the date the slug was last confirmed live, ISO 8601.
	Verified string `json:"verified"`
	// Note carries anything an operator must know before trusting the data,
	// e.g. that a client is live but its data ends years ago.
	Note string `json:"note,omitempty"`
}

// DefaultCatalog is every client verified live on [VerificationDate].
//
//	harriscountytx  Events 200; BodyId 138 "Commissioners Court"; agendas
//	                current through 2026-08 and posted ahead of meetings.
//	cityofdallas    Events 200; BodyId 138 "City Council"; current into 2026.
//	sanantonio      Events 200; BodyId 138 "City Council A Session"; the most
//	                recent event is dated 2021-09-30 — the city has migrated
//	                off Legistar, so this client is history, not a feed.
var DefaultCatalog = []Client{
	{
		Slug: "harriscountytx", Name: "Harris County", Jurisdiction: JurisdictionCounty, State: "TX",
		PrimaryBodyID: 138, PrimaryBodyName: "Commissioners Court",
		Verified: VerificationDate,
	},
	{
		Slug: "cityofdallas", Name: "City of Dallas", Jurisdiction: JurisdictionCity, State: "TX",
		PrimaryBodyID: 138, PrimaryBodyName: "City Council",
		Verified: VerificationDate,
	},
	{
		Slug: "sanantonio", Name: "City of San Antonio", Jurisdiction: JurisdictionCity, State: "TX",
		PrimaryBodyID: 138, PrimaryBodyName: "City Council A Session",
		Verified: VerificationDate,
		Note:     "Live but stale: latest event is 2021-09-30. San Antonio left Legistar; useful for history only.",
	},
}

// UnavailableClient records a government that was looked for on the Legistar
// Web API and is not there, together with the evidence.
//
// It exists so the finding survives. Every Texas county with a data-center
// pipeline looks like it ought to be a one-line catalog addition, and without
// a written record the next person burns an afternoon re-probing the same
// slugs and re-reading the same 500s.
type UnavailableClient struct {
	// Name is the government that was sought.
	Name string `json:"name"`
	// Slug is the client identifier that was probed.
	Slug string `json:"slug"`
	// Reason is what the API answered.
	Reason string `json:"reason"`
	// VerifiedOn is the date the probe was made, ISO 8601.
	VerifiedOn string `json:"verified_on"`
}

// notProvisioned is the shared finding for every slug below: HTTP 500 with
// ExceptionMessage "LegistarConnectionString setting is not set up in InSite
// for client: {slug}" — the vendor's way of saying this government is not a
// Legistar customer under that name.
const notProvisioned = "HTTP 500: LegistarConnectionString not set up in InSite for this client — not a Legistar Web API customer under this slug"

// KnownUnavailable lists the Texas counties probed on [VerificationDate] and
// found absent. Several (Travis, Williamson, Denton, Fort Bend) are exactly
// the counties where data-center projects concentrate; their agendas will need
// a different platform's crawler, not another Legistar slug guess.
var KnownUnavailable = []UnavailableClient{
	{Name: "Travis County", Slug: "traviscountytx", Reason: notProvisioned, VerifiedOn: VerificationDate},
	{Name: "Bexar County", Slug: "bexarcountytx", Reason: notProvisioned, VerifiedOn: VerificationDate},
	{Name: "Fort Bend County", Slug: "fortbendcountytx", Reason: notProvisioned, VerifiedOn: VerificationDate},
	{Name: "Denton County", Slug: "dentoncountytx", Reason: notProvisioned, VerifiedOn: VerificationDate},
	{Name: "Williamson County", Slug: "williamsoncountytx", Reason: notProvisioned, VerifiedOn: VerificationDate},
	{Name: "El Paso County", Slug: "elpasocountytx", Reason: notProvisioned, VerifiedOn: VerificationDate},
}
