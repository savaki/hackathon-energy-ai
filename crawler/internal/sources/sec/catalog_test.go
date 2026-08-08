package sec_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/sources/sec"
)

// slugRe is the shape every query name must have: it appears in job params,
// checkpoint state, artifact keys and natural keys.
var slugRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func TestDefaultQueries_smallAndHighPrecision(t *testing.T) {
	t.Parallel()
	qs := sec.DefaultQueries()
	if len(qs) == 0 {
		t.Fatal("empty catalog")
	}
	if len(qs) > 10 {
		t.Errorf("catalog has %d queries; it is documented as deliberately small", len(qs))
	}
	seen := map[string]bool{}
	for _, q := range qs {
		if !slugRe.MatchString(q.Name) {
			t.Errorf("query name %q is not a slug", q.Name)
		}
		if seen[q.Name] {
			t.Errorf("duplicate query name %q", q.Name)
		}
		seen[q.Name] = true
		if strings.TrimSpace(q.Phrase) == "" {
			t.Errorf("query %s has no phrase", q.Name)
		}
		if len(q.Forms) == 0 {
			t.Errorf("query %s is not form-scoped; unscoped queries are where precision goes to die", q.Name)
		}
		if q.Version < 1 {
			t.Errorf("catalog query %s has version %d; shipped queries are versioned from 1", q.Name, q.Version)
		}
		if q.Rationale == "" {
			t.Errorf("query %s has no rationale", q.Name)
		}
		if sec.IsAdHoc(q.Name) {
			t.Errorf("catalog query %s collides with the ad-hoc namespace", q.Name)
		}
	}
}

func TestQueryByName(t *testing.T) {
	t.Parallel()
	q, ok := sec.QueryByName("interconnection-agreement")
	if !ok {
		t.Fatal("interconnection-agreement not in catalog")
	}
	if q.Phrase != "interconnection agreement" {
		t.Errorf("phrase = %q", q.Phrase)
	}
	if _, ok := sec.QueryByName("no-such-query"); ok {
		t.Error("QueryByName found a query that does not exist")
	}
}

func TestAdHocQuery(t *testing.T) {
	t.Parallel()
	a := sec.AdHocQuery("Blue Ridge Solar, LLC", nil)
	b := sec.AdHocQuery("Blue Ridge Solar, LLC", nil)
	if a.Name != b.Name {
		t.Errorf("ad-hoc naming not deterministic: %q != %q", a.Name, b.Name)
	}
	if a.Name != "adhoc-blue-ridge-solar-llc" {
		t.Errorf("ad-hoc name = %q", a.Name)
	}
	if !sec.IsAdHoc(a.Name) {
		t.Error("IsAdHoc(ad-hoc name) = false")
	}
	if a.Version != 0 {
		t.Errorf("ad-hoc version = %d, want 0", a.Version)
	}
	if len(a.Forms) == 0 {
		t.Error("ad-hoc query should default to the periodic form set")
	}
	if a.Phrase != "Blue Ridge Solar, LLC" {
		t.Errorf("ad-hoc phrase = %q, want the original casing preserved for exact match", a.Phrase)
	}
}

func TestKnownUnavailable_recordsTheTranscriptWalls(t *testing.T) {
	t.Parallel()
	want := map[string]bool{"seekingalpha.com": false, "fool.com": false}
	for _, u := range sec.KnownUnavailable {
		for host := range want {
			if strings.Contains(u.URL, host) {
				want[host] = true
			}
		}
		if u.Reason == "" || u.Blocker == "" || u.VerifiedOn == "" {
			t.Errorf("%s: incomplete finding %+v", u.Name, u)
		}
	}
	for host, found := range want {
		if !found {
			t.Errorf("KnownUnavailable does not record %s; the finding must survive", host)
		}
	}
}
