package conferences

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// ErrNotAnArray is returned when the agenda endpoint serves something other
// than a top-level JSON array.
//
// The distinction matters enough to have its own sentinel. The endpoint answers
// an unknown eventName with HTTP 200 and a body that is not an array, so
// "someone typo'd a slug" and "the API changed shape" would otherwise both
// surface as a decode error and both be retried forever.
var ErrNotAnArray = errors.New("conferences: agenda response is not a top-level JSON array")

// ErrEmptyAgenda is returned when the endpoint serves a well-formed but empty
// array. It is a legitimate answer for an event whose programme is not yet
// published, and is reported rather than silently emitting zero records.
var ErrEmptyAgenda = errors.New("conferences: agenda response is an empty array")

// AgendaRequiredFields are the session keys whose absence is treated as schema
// drift rather than as missing data.
//
// Absence, not nullity. eventName is null on every session object observed —
// that is data, and the slug lives on the nested speaker rows instead. A key
// vanishing from the JSON means the API changed shape, and continuing would
// emit a run of records with silently empty titles.
var AgendaRequiredFields = []string{
	"publishedSessionId",
	"title",
	"startDateTime",
	"endDateTime",
	"user",
}

// agendaSession mirrors the wire format of one session. It is separate from
// [SessionRecord] because the wire names are neither idiomatic nor stable, and
// because every string needs normalising and every timestamp needs a parser
// that copes with two different separators.
type agendaSession struct {
	ID                     int64          `json:"id"`
	PublishedSessionID     string         `json:"publishedSessionId"`
	PublishedSessionIDReal string         `json:"publishedSessionIdReal"`
	PublishedSessionDate   string         `json:"publishedSessionDate"`
	EventID                string         `json:"eventId"`
	EventName              string         `json:"eventName"`
	Title                  string         `json:"title"`
	Room                   string         `json:"room"`
	Type                   string         `json:"type"`
	Description            string         `json:"description"`
	Description2           string         `json:"description2"`
	SessionCategories      string         `json:"sessionCategories"`
	StartDateTime          string         `json:"startDateTime"`
	EndDateTime            string         `json:"endDateTime"`
	CreatedAt              string         `json:"createdAt"`
	UpdatedAt              string         `json:"updatedAt"`
	PSModifiedDate         string         `json:"pS_ModifiedDate"`
	HideSession            string         `json:"hideSession"`
	User                   []agendaUser   `json:"user"`
	Categories             []agendaCatSet `json:"session_categories"`
}

// agendaCatSet is the structured form of the categories that sessionCategories
// serves as one comma-joined string. It is read in preference to the string
// because a category whose label legitimately contains a comma — and several
// do, e.g. "Contracting, competition and demand" — cannot be recovered from the
// joined form.
type agendaCatSet struct {
	ID      string            `json:"id"`
	Options []agendaCatOption `json:"options"`
}

// agendaCatOption is one category value.
type agendaCatOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Value string `json:"value"`
}

// agendaUser mirrors one nested speaker row.
//
// The contact fields (email, phone, mobile, fax, poBox, street, city, state,
// postCode) are deliberately not declared. They are present on the wire and
// were null in 100% of 1,647 rows measured on 2026-08-06; not declaring them is
// what keeps them out of [SpeakerRecord] even if the publisher starts
// populating them, which would be a decision to take deliberately rather than
// inherit.
type agendaUser struct {
	// ID is per-appearance and differs for the same person in two sessions.
	// It is NOT the speaker identity; APIID is.
	ID    int64 `json:"id"`
	APIID int64 `json:"apiId"`

	PublishedSessionID string `json:"publishedSessionId"`
	EventName          string `json:"eventName"`

	Name       string `json:"name"`
	FirstName  string `json:"firstName"`
	LastName   string `json:"lastName"`
	Salutation string `json:"salutation"`
	JobTitle   string `json:"jobTitle"`
	Company    string `json:"company"`
	Country    string `json:"country"`

	CompanyCountry string `json:"companyCountry"`
	Biography      string `json:"biography"`
	Avatar         string `json:"avatar"`
	CompanyLogo    string `json:"companyLogo"`
	LinkedinLink   string `json:"linkedinLink"`
	IsModerator    bool   `json:"isModerator"`
	OrderID        int    `json:"orderId"`
}

// Agenda is a decoded agenda payload: the sessions, plus what the decode
// learned about the shape of the response.
type Agenda struct {
	// Sessions are the sessions in published order.
	Sessions []agendaSession
	// SpeakerRows is the number of nested speaker rows across all sessions,
	// i.e. appearances rather than people.
	SpeakerRows int
	// EventSlug is the slug the payload identifies itself with. It comes from
	// the nested speaker rows, because the session objects carry a null
	// eventName. Empty when no session had a speaker.
	EventSlug string
	// EventID is the publisher's numeric event id, from the sessions.
	EventID string
}

// SchemaDriftError reports that a required key vanished from a response.
type SchemaDriftError struct {
	// Dataset names what was being decoded.
	Dataset string
	// Missing lists the absent keys.
	Missing []string
}

// Error implements the error interface.
func (e *SchemaDriftError) Error() string {
	return fmt.Sprintf("conferences: %s: response is missing required field(s) %s — the API changed shape",
		e.Dataset, strings.Join(e.Missing, ", "))
}

// ErrSchemaDrift is wrapped by every [SchemaDriftError].
var ErrSchemaDrift = errors.New("conferences: schema drift")

// Unwrap makes errors.Is(err, ErrSchemaDrift) match.
func (e *SchemaDriftError) Unwrap() error { return ErrSchemaDrift }

// DecodeAgenda decodes an agenda response.
//
// The response is a top-level JSON ARRAY of session objects, not an object with
// a data member. Decoding into a struct or a map — the reflex when an endpoint
// is called "GetAllAgendaData…" — fails outright, which is why [ErrNotAnArray]
// names the shape rather than surfacing an opaque unmarshal error.
//
// Only the first session is checked for schema drift: the endpoint returns a
// homogeneous projection, so checking all 175 would multiply the cost for no
// additional signal.
func DecodeAgenda(body []byte) (Agenda, error) {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return Agenda{}, fmt.Errorf("%w: response body is empty", ErrNotAnArray)
	}
	if trimmed[0] != '[' {
		return Agenda{}, fmt.Errorf("%w: body starts with %q (an unknown eventName is answered with HTTP 200 and a non-array body)",
			ErrNotAnArray, firstRunes(trimmed, 60))
	}

	var raw []json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return Agenda{}, fmt.Errorf("conferences: decode agenda array: %w", err)
	}
	if len(raw) == 0 {
		return Agenda{}, ErrEmptyAgenda
	}
	if err := checkAgendaFields(raw[0]); err != nil {
		return Agenda{}, err
	}

	out := Agenda{Sessions: make([]agendaSession, 0, len(raw))}
	for i, r := range raw {
		var s agendaSession
		if err := json.Unmarshal(r, &s); err != nil {
			return Agenda{}, fmt.Errorf("conferences: agenda session %d: %w", i, err)
		}
		out.Sessions = append(out.Sessions, s)
		out.SpeakerRows += len(s.User)
		if out.EventID == "" {
			out.EventID = field.Norm(s.EventID)
		}
		if out.EventSlug == "" {
			// The session objects carry eventName: null; the nested speaker
			// rows carry the slug. Reading it from the payload rather than
			// trusting the request parameter means a stored artifact can be
			// re-parsed without its job params.
			for _, u := range s.User {
				if v := field.Norm(u.EventName); v != "" {
					out.EventSlug = v
					break
				}
			}
		}
	}
	return out, nil
}

// checkAgendaFields verifies every required key is present in a session object.
// A key present with a null value passes: null is data.
func checkAgendaFields(raw json.RawMessage) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("conferences: agenda session is not an object: %w", err)
	}
	var missing []string
	for _, k := range AgendaRequiredFields {
		if _, ok := m[k]; !ok {
			missing = append(missing, k)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return &SchemaDriftError{Dataset: "agenda", Missing: missing}
}

// firstRunes truncates by rune, never by byte, so a multi-byte character at the
// cut point cannot leave invalid UTF-8 in an error string.
func firstRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// agendaTimeLayouts are the layouts this API actually uses.
//
// The response mixes two separators *within the same object*: startDateTime is
// "2026-09-14T13:00:00" and endDateTime is "2026-09-14 13:30:00". That held for
// 100% of 481 sessions across five events on 2026-08-06 — it is not an
// occasional stray, it is how the serialiser is built — but keying the parse to
// the field name would break the moment they fix it, so every timestamp is
// tried against both.
//
// None of these carry a zone. See [TimeBasisLocalWallClock].
var agendaTimeLayouts = []string{
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05",
	"2006-01-02T15:04:05.000",
	"2006-01-02 15:04:05.000",
	"2006-01-02T15:04",
	"2006-01-02 15:04",
	"2006-01-02",
}

// ParseAgendaTime parses one of the API's zone-less timestamps.
//
// It accepts both the "T" and the space separator, and returns the zero time
// with a nil error for an absent value — an unscheduled session is missing
// data, not a broken response. A value that is present and unparseable IS an
// error, because that is drift.
//
// The result is the published wall clock stored in UTC. It is not an instant:
// the API publishes no timezone and the venue is not in the payload. Records
// built from it carry [TimeBasisLocalWallClock] to say so.
func ParseAgendaTime(s string) (time.Time, error) {
	s = field.Norm(s)
	if s == "" {
		return time.Time{}, nil
	}
	for _, layout := range agendaTimeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			// A 1900-or-earlier value is the null-date sentinel this domain
			// uses; treat it as absent rather than as a date.
			if t.Year() <= 1900 {
				return time.Time{}, nil
			}
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("conferences: unparseable agenda timestamp %q (want %s or %s)",
		s, agendaTimeLayouts[0], agendaTimeLayouts[1])
}

// observedAt returns the session's own last-modified time, falling back through
// the other timestamps the publisher serves. It never falls back to the fetch
// time: ObservedAt is the source's notion of when the fact was true, and a zero
// value is the honest answer when the source publishes none.
func (s agendaSession) observedAt() time.Time {
	for _, candidate := range []string{s.UpdatedAt, s.PSModifiedDate, s.PublishedSessionDate, s.CreatedAt} {
		if t, err := ParseAgendaTime(candidate); err == nil && !t.IsZero() {
			return t
		}
	}
	return time.Time{}
}

// sessionID returns the stable published identifier, falling back to the
// internal id. publishedSessionId is preferred because it is what the
// publisher's own URLs use.
func (s agendaSession) sessionID() string {
	if v := field.Norm(s.PublishedSessionID); v != "" {
		return v
	}
	if v := field.Norm(s.PublishedSessionIDReal); v != "" {
		return v
	}
	if s.ID != 0 {
		return strconv.FormatInt(s.ID, 10)
	}
	return ""
}

// tracks returns the session's categories, preferring the structured form.
//
// sessionCategories is a comma-joined string and is lossy: several live labels
// contain a comma, so splitting it invents categories that do not exist. The
// nested session_categories array carries the same values structurally and is
// used whenever it is populated.
func (s agendaSession) tracks() []string {
	var out []string
	for _, set := range s.Categories {
		for _, opt := range set.Options {
			label := field.Norm(opt.Label)
			if label == "" {
				label = field.Norm(opt.Value)
			}
			if label != "" {
				out = append(out, label)
			}
		}
	}
	if len(out) == 0 {
		for _, part := range strings.Split(s.SessionCategories, ",") {
			if v := field.Norm(part); v != "" {
				out = append(out, v)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// hidden reports whether the publisher has marked the session as hidden. The
// flag arrives as the string "True"/"False", not as a JSON boolean.
func (s agendaSession) hidden() bool {
	return strings.EqualFold(field.Norm(s.HideSession), "true")
}

// abstract returns the description with HTML stripped, preferring the primary
// description and falling back to the secondary one.
func (s agendaSession) abstract() string {
	if v := StripHTML(s.Description); v != "" {
		return v
	}
	return StripHTML(s.Description2)
}

// speakerID returns the stable per-person identifier within an event.
//
// apiId, not id. The "id" field is per-appearance: the same person appearing in
// three sessions has three different ids and one apiId. Keying on id would emit
// 552 speaker rows where there are 506 people, each with a single session,
// which is exactly the shape a "speakers and the sessions they appear in"
// dataset must not have.
func (u agendaUser) speakerID() string {
	if u.APIID != 0 {
		return strconv.FormatInt(u.APIID, 10)
	}
	if u.ID != 0 {
		return strconv.FormatInt(u.ID, 10)
	}
	return ""
}

// NormaliseLinkedIn cleans a published LinkedIn URL, returning "" when the
// value cannot be made into one.
//
// Live values need all of this: "www.linkedin.com/in/beinggrahul" has no
// scheme, and a Clarion sameAs entry contains a literal "%20" left over from a
// copy-paste ("linkedin.com/in/%20aimee-mills-368b3826"), which resolves to a
// 404. Both are fixed rather than dropped, because a profile URL that does not
// resolve is worse than useless on a record about a real person.
//
// A value that is not a LinkedIn URL at all returns "": schema.org sameAs
// legitimately carries Twitter, personal sites and ORCID, and putting one of
// those in a field named LinkedInURL would be a lie.
func NormaliseLinkedIn(raw string) string {
	s := field.Norm(raw)
	if s == "" {
		return ""
	}
	// Strip percent-encoded whitespace anywhere in the string; it is never
	// meaningful in a profile path and is present in real data.
	s = strings.ReplaceAll(s, "%20", "")
	s = strings.ReplaceAll(s, "%09", "")
	if !strings.Contains(s, "://") {
		s = "https://" + strings.TrimPrefix(s, "//")
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host != "linkedin.com" && !strings.HasSuffix(host, ".linkedin.com") {
		return ""
	}
	if u.Scheme != "https" {
		u.Scheme = "https"
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if u.Path == "" {
		// A bare linkedin.com with no profile path identifies nobody.
		return ""
	}
	return u.String()
}
