package conferences_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/sources/conferences"
)

// The response is a top-level ARRAY. Decoding into an object is the reflex an
// endpoint called "GetAllAgendaData…" invites, and it fails outright — so the
// shape is pinned rather than assumed.
func TestDecodeAgenda_topLevelArrayShapes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		fixture     string
		body        string
		wantErr     error
		wantSess    int
		wantSpeaker int
		wantSlug    string
		wantEventID string
	}{
		{
			name: "a real captured array decodes", fixture: "gastech_agenda.json",
			wantSess: 5, wantSpeaker: 11, wantSlug: "gastech-2026", wantEventID: "202",
		},
		{
			name:    "an empty array is a real answer, not a decode failure",
			fixture: "gastech_agenda_empty.json", wantErr: conferences.ErrEmptyAgenda,
		},
		{
			name:    "a top-level object is refused by shape, not by unmarshal error",
			fixture: "gastech_agenda_object.json", wantErr: conferences.ErrNotAnArray,
		},
		{name: "an empty body is refused", body: "", wantErr: conferences.ErrNotAnArray},
		{name: "whitespace only is refused", body: "   \n\t ", wantErr: conferences.ErrNotAnArray},
		{name: "an HTML error page is refused by shape", body: "<html><body>502</body></html>", wantErr: conferences.ErrNotAnArray},
		{
			name: "a truncated array is a decode error, not a shape error",
			body: `[{"publishedSessionId":"1"`, wantErr: nil, // checked below
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			body := []byte(tt.body)
			if tt.fixture != "" {
				body = fixture(t, tt.fixture)
			}
			got, err := conferences.DecodeAgenda(body)
			switch {
			case tt.wantErr != nil:
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				return
			case strings.HasPrefix(tt.name, "a truncated"):
				if err == nil {
					t.Fatal("a truncated array decoded without error")
				}
				if errors.Is(err, conferences.ErrNotAnArray) {
					t.Error("a truncated array reported as ErrNotAnArray; the shape was right, the bytes were not")
				}
				return
			case err != nil:
				t.Fatalf("DecodeAgenda: %v", err)
			}
			if len(got.Sessions) != tt.wantSess {
				t.Errorf("sessions = %d, want %d", len(got.Sessions), tt.wantSess)
			}
			if got.SpeakerRows != tt.wantSpeaker {
				t.Errorf("speaker rows = %d, want %d", got.SpeakerRows, tt.wantSpeaker)
			}
			if got.EventSlug != tt.wantSlug {
				t.Errorf("EventSlug = %q, want %q (the session objects carry eventName:null; "+
					"the slug lives on the nested speaker rows)", got.EventSlug, tt.wantSlug)
			}
			if got.EventID != tt.wantEventID {
				t.Errorf("EventID = %q, want %q", got.EventID, tt.wantEventID)
			}
		})
	}
}

// A key vanishing from the response is drift and must fail loudly. A key
// present with a null value is data and must not.
func TestDecodeAgenda_missingKeyIsDriftButNullIsData(t *testing.T) {
	t.Parallel()

	full := `[{"publishedSessionId":"1","title":"T","startDateTime":"2026-01-01T09:00:00",` +
		`"endDateTime":"2026-01-01 10:00:00","user":[]}]`

	t.Run("every required key present decodes", func(t *testing.T) {
		t.Parallel()
		if _, err := conferences.DecodeAgenda([]byte(full)); err != nil {
			t.Fatalf("DecodeAgenda: %v", err)
		}
	})

	t.Run("null values are data, not drift", func(t *testing.T) {
		t.Parallel()
		nulled := `[{"publishedSessionId":null,"title":null,"startDateTime":null,` +
			`"endDateTime":null,"user":null}]`
		if _, err := conferences.DecodeAgenda([]byte(nulled)); err != nil {
			t.Fatalf("a response of nulls must decode; nullity is data: %v", err)
		}
	})

	for _, key := range conferences.AgendaRequiredFields {
		t.Run("missing "+key+" is drift", func(t *testing.T) {
			t.Parallel()
			var one map[string]json.RawMessage
			var arr []map[string]json.RawMessage
			if err := json.Unmarshal([]byte(full), &arr); err != nil {
				t.Fatal(err)
			}
			one = arr[0]
			delete(one, key)
			body, err := json.Marshal([]map[string]json.RawMessage{one})
			if err != nil {
				t.Fatal(err)
			}
			_, err = conferences.DecodeAgenda(body)
			if !errors.Is(err, conferences.ErrSchemaDrift) {
				t.Fatalf("err = %v, want ErrSchemaDrift", err)
			}
			var drift *conferences.SchemaDriftError
			if !errors.As(err, &drift) {
				t.Fatalf("err = %v, want a *SchemaDriftError naming the key", err)
			}
			if len(drift.Missing) != 1 || drift.Missing[0] != key {
				t.Errorf("Missing = %v, want [%s]", drift.Missing, key)
			}
		})
	}
}

// The API mixes separators WITHIN one object: startDateTime uses "T" and
// endDateTime uses a space. That held for 100% of 481 sessions across five
// events, but every timestamp is tried against both layouts so a fix at the
// publisher does not break us.
func TestParseAgendaTime_acceptsBothSeparators(t *testing.T) {
	t.Parallel()

	want := time.Date(2026, 9, 14, 13, 30, 0, 0, time.UTC)
	tests := []struct {
		name    string
		in      string
		want    time.Time
		wantErr bool
	}{
		{name: "T separator, as startDateTime uses", in: "2026-09-14T13:30:00", want: want},
		{name: "space separator, as endDateTime uses", in: "2026-09-14 13:30:00", want: want},
		{name: "T with milliseconds", in: "2026-09-14T13:30:00.000", want: want},
		{name: "space with milliseconds", in: "2026-09-14 13:30:00.000", want: want},
		{name: "minute precision", in: "2026-09-14T13:30", want: want.Add(-30 * time.Minute).Add(30 * time.Minute)},
		{name: "date only", in: "2026-09-14", want: time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC)},
		{name: "surrounding whitespace is tolerated", in: "  2026-09-14 13:30:00 ", want: want},
		{name: "empty is absent, not an error", in: "", want: time.Time{}},
		{name: "the 1900 null sentinel is absent", in: "1900-01-01 00:00:00", want: time.Time{}},
		{name: "a present but unreadable value is an error", in: "14/09/2026 1:30 PM", wantErr: true},
		{name: "prose is an error", in: "TBC", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := conferences.ParseAgendaTime(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ParseAgendaTime(%q) = %v, want an error", tt.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseAgendaTime(%q): %v", tt.in, err)
			}
			if !got.Equal(tt.want) {
				t.Errorf("ParseAgendaTime(%q) = %v, want %v", tt.in, got, tt.want)
			}
			if !got.IsZero() && got.Location() != time.UTC {
				t.Errorf("location = %v, want UTC so the content hash is stable", got.Location())
			}
		})
	}
}

// The real fixture is the strongest form of this assertion: every session in it
// has a "T" start and a space end, because that is what the API serves.
func TestParseAgendaTime_theCapturedFixtureUsesBothSeparators(t *testing.T) {
	t.Parallel()

	var raw []map[string]any
	if err := json.Unmarshal(fixture(t, "gastech_agenda.json"), &raw); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	tSep, spaceSep := 0, 0
	for _, s := range raw {
		start, _ := s["startDateTime"].(string)
		end, _ := s["endDateTime"].(string)
		if len(start) > 10 && start[10] == 'T' {
			tSep++
		}
		if len(end) > 10 && end[10] == ' ' {
			spaceSep++
		}
		if _, err := conferences.ParseAgendaTime(start); err != nil {
			t.Errorf("start %q: %v", start, err)
		}
		if _, err := conferences.ParseAgendaTime(end); err != nil {
			t.Errorf("end %q: %v", end, err)
		}
	}
	if tSep != len(raw) || spaceSep != len(raw) {
		t.Errorf("fixture has %d/%d T-separated starts and %d/%d space-separated ends; "+
			"the split this parser exists for is no longer represented in the fixture",
			tSep, len(raw), spaceSep, len(raw))
	}
}

func TestNormaliseLinkedIn(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{"a canonical profile passes through", "https://www.linkedin.com/in/saman-gul-31284554/", "https://www.linkedin.com/in/saman-gul-31284554"},
		{"a scheme-less value gains https", "www.linkedin.com/in/beinggrahul", "https://www.linkedin.com/in/beinggrahul"},
		{"a protocol-relative value gains https", "//linkedin.com/in/x", "https://linkedin.com/in/x"},
		{"http is upgraded", "http://linkedin.com/in/x", "https://linkedin.com/in/x"},
		{"an encoded space is removed", "https://www.linkedin.com/in/%20aimee-mills-368b3826", "https://www.linkedin.com/in/aimee-mills-368b3826"},
		{"surrounding whitespace is trimmed", "  https://linkedin.com/in/x\n", "https://linkedin.com/in/x"},
		{"a regional subdomain is accepted", "https://uk.linkedin.com/in/x", "https://uk.linkedin.com/in/x"},
		{"empty stays empty", "", ""},
		{"a non-LinkedIn profile is not relabelled", "https://twitter.com/someone", ""},
		{"a personal site is not relabelled", "https://example.com/~me", ""},
		{"a bare linkedin.com identifies nobody", "https://www.linkedin.com/", ""},
		{"a lookalike host is refused", "https://linkedin.com.evil.example/in/x", ""},
		{"garbage is refused", "n/a", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := conferences.NormaliseLinkedIn(tt.in); got != tt.want {
				t.Errorf("NormaliseLinkedIn(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestStripHTML(t *testing.T) {
	t.Parallel()

	tests := []struct{ name, in, want string }{
		{"plain text is untouched", "Hello world", "Hello world"},
		{"tags become spaces, never nothing", "Line1<br>Line2", "Line1 Line2"},
		{"paragraphs collapse", "<p>A</p>\n<p>B</p>", "A B"},
		{"entities are decoded", "Gas &amp; LNG", "Gas & LNG"},
		{"non-breaking spaces become ordinary ones", "data&nbsp;centres", "data centres"},
		{"attributes containing > survive", `<a title="a>b">x</a>`, `b">x`},
		{"empty stays empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := conferences.StripHTML(tt.in); got != tt.want {
				t.Errorf("StripHTML(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
