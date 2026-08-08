package conferences_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/sources/conferences"
)

func TestDCWCrawler_contract(t *testing.T) {
	t.Parallel()

	c := conferences.NewDCW(conferences.DCWConfig{})
	if c.Name() != conferences.DCWName {
		t.Errorf("Name() = %q, want %q", c.Name(), conferences.DCWName)
	}
	if !c.RobotsRestricted() {
		t.Error("RobotsRestricted() = false; schedule.dcwpower.com names ClaudeBot with Disallow: /")
	}
	if len(c.Seeds()) == 0 {
		t.Error("Seeds() is empty; the source would look like one with no work rather than one that refuses")
	}
}

// The load-bearing test: every job kind refuses, and NOTHING is requested.
// Asserting only on the error would pass for a crawler that fetched first and
// discarded the response.
func TestDCWCrawler_everyJobKindRefusesWithoutMakingARequest(t *testing.T) {
	t.Parallel()

	for _, kind := range []core.JobKind{core.KindDiscover, core.KindFetch, core.KindParse, "sideways"} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()

			store := newMemStore()
			deps := core.Deps{
				// Any request through this fails the test.
				HTTP:  forbiddenHTTP{t},
				Store: store,
				Clock: newClock(testTime),
				Log:   &capturingLogger{},
			}
			c := conferences.NewDCW(conferences.DCWConfig{})
			res, err := c.Handle(context.Background(), core.Job{
				Source: conferences.DCWName, Kind: kind,
			}, deps)

			if !errors.Is(err, conferences.ErrDCWRobotsRestricted) {
				t.Fatalf("err = %v, want ErrDCWRobotsRestricted", err)
			}
			if !reflect.DeepEqual(res, core.Result{}) {
				t.Errorf("result = %+v, want the zero Result", res)
			}
			if keys := store.keysUnder(t, ""); len(keys) != 0 {
				t.Errorf("the refusal wrote %v to the object store", keys)
			}
			// The refusal must name the rule, not just say "not allowed".
			// Someone will want to argue with this decision, and the argument
			// should start from the publisher's own words.
			for _, want := range []string{"ClaudeBot", "Disallow: /", "Content-Signal"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal does not quote %q:\n%v", want, err)
				}
			}
		})
	}
}

// There is deliberately no override. If a config field ever appears that could
// enable a fetch, this test is where the decision gets re-argued.
func TestDCWCrawler_hasNoOverrideField(t *testing.T) {
	t.Parallel()

	typ := reflect.TypeOf(conferences.DCWConfig{})
	for i := range typ.NumField() {
		name := strings.ToLower(typ.Field(i).Name)
		if strings.Contains(name, "allow") || strings.Contains(name, "override") ||
			strings.Contains(name, "force") || strings.Contains(name, "ignore") {
			t.Errorf("DCWConfig has a field %q that looks like a robots override. "+
				"This source names our crawler class individually in robots.txt; there is no version of "+
				"overriding that is not simply ignoring what the publisher said. If this field is "+
				"deliberate, that is a decision to defend in review, not a test to delete.",
				typ.Field(i).Name)
		}
	}
}

// The quoted rule is evidence and must stay complete.
func TestDCWRobotsRule_namesEveryDisallowedAgent(t *testing.T) {
	t.Parallel()

	for _, agent := range []string{
		"Amazonbot", "Applebot-Extended", "Bytespider", "CCBot", "ClaudeBot",
		"Google-Extended", "GPTBot", "meta-externalagent",
	} {
		if !strings.Contains(conferences.DCWRobotsRule, agent) {
			t.Errorf("DCWRobotsRule does not name %q; the quote is the evidence for the exclusion", agent)
		}
	}
	if !strings.Contains(conferences.DCWRobotsRule, "ai-train=no") {
		t.Error("DCWRobotsRule drops the Content-Signal header")
	}
}

func TestKnownUnavailable_recordsTheDeadEnds(t *testing.T) {
	t.Parallel()

	if len(conferences.KnownUnavailable) == 0 {
		t.Fatal("KnownUnavailable is empty; the findings exist so nobody rediscovers them")
	}
	wantNames := []string{"CERAWeek", "Reuters Events"}
	for _, want := range wantNames {
		var found bool
		for _, u := range conferences.KnownUnavailable {
			if strings.Contains(u.Name, want) {
				found = true
			}
		}
		if !found {
			t.Errorf("KnownUnavailable does not record %q", want)
		}
	}
	for _, u := range conferences.KnownUnavailable {
		if u.URL == "" || u.Reason == "" || u.VerifiedOn == "" || u.Blocker == "" {
			t.Errorf("entry %+v is incomplete; a finding without a date or a reason is folklore", u)
		}
		if u.Name == conferences.DCWName || strings.Contains(u.URL, conferences.DCWScheduleHost) {
			t.Errorf("%s is in KnownUnavailable, but it has a real registered crawler that reports the "+
				"restriction through `crawlctl sources`", u.Name)
		}
	}
}
