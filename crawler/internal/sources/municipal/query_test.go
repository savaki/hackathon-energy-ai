package municipal_test

import (
	"net/url"
	"testing"

	"github.com/matt/energy-crawler/internal/sources/municipal"
)

// The exact byte form is pinned deliberately: the URL is the stub-HTTP key in
// every crawler test and the provenance stamped on every artifact, so an
// encoding change is a behaviour change, not a cosmetic one.
func TestQueryURL_exactForm(t *testing.T) {
	t.Parallel()
	got := municipal.QueryURL(municipal.Austin, "2024-01-01T00:00:00.000", 2, 0)
	want := "https://data.austintexas.gov/resource/3syk-w9eu.json" +
		"?%24limit=2&%24offset=0" +
		"&%24order=applieddate%2Cpermit_number" +
		"&%24where=permit_class_mapped%3D%27Commercial%27+AND+applieddate+%3E%3D+%272024-01-01T00%3A00%3A00.000%27"
	if got != want {
		t.Errorf("QueryURL =\n  %s\nwant\n  %s", got, want)
	}
}

func TestQueryURL_components(t *testing.T) {
	t.Parallel()
	raw := municipal.QueryURL(municipal.Austin, "2026-08-03T00:00:00.000", 1000, 3000)
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %s: %v", raw, err)
	}
	if u.Host != municipal.Austin.Host {
		t.Errorf("host = %q, want %q", u.Host, municipal.Austin.Host)
	}
	if want := "/resource/3syk-w9eu.json"; u.Path != want {
		t.Errorf("path = %q, want %q", u.Path, want)
	}
	q := u.Query()
	tests := map[string]string{
		"$limit":  "1000",
		"$offset": "3000",
		"$order":  "applieddate,permit_number",
		"$where":  "permit_class_mapped='Commercial' AND applieddate >= '2026-08-03T00:00:00.000'",
	}
	for k, want := range tests {
		if got := q.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}

func TestQueryURL_deterministic(t *testing.T) {
	t.Parallel()
	a := municipal.QueryURL(municipal.Austin, "2024-01-01T00:00:00.000", 1000, 0)
	b := municipal.QueryURL(municipal.Austin, "2024-01-01T00:00:00.000", 1000, 0)
	if a != b {
		t.Errorf("equal inputs produced different URLs:\n  %s\n  %s", a, b)
	}
	if c := municipal.QueryURL(municipal.Austin, "2024-01-01T00:00:00.000", 1000, 1000); c == a {
		t.Error("different offsets produced the same URL; paging would refetch page 0 forever")
	}
}
