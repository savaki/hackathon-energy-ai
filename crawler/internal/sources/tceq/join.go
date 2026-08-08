package tceq

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/field"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// LinkedDataset is the dataset name for joined records.
const LinkedDataset = "linked_project"

// Match strategies reported on [LinkedProject.MatchedBy].
const (
	// MatchRN means the NSR row and the permit-search rows share an RN. This is
	// the working leg.
	MatchRN = "rn"
	// MatchCN means the join fell back to the Customer Number.
	//
	// Currently unreachable in practice: opCnNumber was null on every record
	// sampled from the live API. The leg is implemented so that it starts
	// working the day TCEQ populates the field, and so that its absence is
	// visible in the data rather than assumed.
	MatchCN = "cn"
	// MatchNone means no permit-search record matched. The NSR row is still
	// emitted — a project we cannot geocode is a project we still know about,
	// and dropping it would understate the pipeline.
	MatchNone = "none"
)

// LinkedProject is one NSR application with whatever permit-search rows
// describe the same site.
//
// Matches is a slice, not a single record, because one RN routinely carries
// several permit rows: a site with a registration, a PSD permit and a GHG PSD
// permit appears three times in the API for one NSR application. Collapsing
// them to the first would silently discard two authorisations.
type LinkedProject struct {
	// Application is the NSR side — permit numbers, project type, and the
	// received date, which is the date to reason about.
	Application NSRApplication `json:"application"`
	// Matches are the permit-search rows sharing the join key, ordered by
	// AddnID so the record is stable across runs.
	Matches []PermitSearchRecord `json:"matches,omitempty"`
	// MatchedBy is [MatchRN], [MatchCN] or [MatchNone].
	MatchedBy string `json:"matched_by"`
	// Unmatched is true when MatchedBy is [MatchNone]. Denormalised so a
	// downstream filter does not have to know the vocabulary.
	Unmatched bool `json:"unmatched"`

	// Latitude and Longitude come from the first match that carries them. Zero
	// when nothing matched or no match was geocoded.
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	// HasCoordinates distinguishes "at 0,0" from "no coordinates".
	HasCoordinates bool `json:"has_coordinates"`

	// JoinKey is the value the match was made on, for auditing.
	JoinKey string `json:"join_key,omitempty"`
}

// NaturalKey returns the key parts identifying this linked record.
//
// The RN is first because it is the site identity, but it is empty on
// unmatched rows, which is why the permit number follows: together they are
// unique even when the RN is absent.
func (l LinkedProject) NaturalKey() []string {
	return []string{l.Application.RN, l.Application.PermitNumber, l.Application.ProjectNumber}
}

// normKey normalises a join key: trimmed, collapsed and upper-cased, so that
// "rn112247101" and "RN112247101 " are the same site.
func normKey(s string) string { return strings.ToUpper(field.Norm(s)) }

// Join links NSR applications to permit-search records.
//
// The RN leg is tried first, then the CN leg. Every NSR application produces
// exactly one [LinkedProject], matched or not, so len(Join(nsr, ps)) == len(nsr)
// and no application can be lost in the join.
//
// The result is deterministic: input order does not affect which matches an
// application gets, and matches are sorted by AddnID. Running Join twice over
// the same data, in any order, produces the same records and therefore the same
// RecordIDs.
func Join(nsr []NSRApplication, ps []PermitSearchRecord) []LinkedProject {
	byRN := make(map[string][]PermitSearchRecord, len(ps))
	byCN := make(map[string][]PermitSearchRecord)
	for _, r := range ps {
		if k := normKey(r.RegNumber); k != "" {
			byRN[k] = append(byRN[k], r)
		}
		if k := normKey(r.OpCnNumber); k != "" {
			byCN[k] = append(byCN[k], r)
		}
	}
	for k := range byRN {
		sortMatches(byRN[k])
	}
	for k := range byCN {
		sortMatches(byCN[k])
	}

	out := make([]LinkedProject, 0, len(nsr))
	for _, app := range nsr {
		l := LinkedProject{Application: app, MatchedBy: MatchNone, Unmatched: true}
		if k := normKey(app.RN); k != "" {
			if m := byRN[k]; len(m) > 0 {
				l.Matches, l.MatchedBy, l.Unmatched, l.JoinKey = m, MatchRN, false, k
			}
		}
		if l.Unmatched {
			if k := normKey(app.CNNumber); k != "" {
				if m := byCN[k]; len(m) > 0 {
					l.Matches, l.MatchedBy, l.Unmatched, l.JoinKey = m, MatchCN, false, k
				}
			}
		}
		for _, m := range l.Matches {
			if m.HasCoordinates() {
				l.Latitude, l.Longitude, l.HasCoordinates = m.Latitude, m.Longitude, true
				break
			}
		}
		out = append(out, l)
	}
	return out
}

// sortMatches orders matches by AddnID, then RegNumber, so a LinkedProject
// hashes identically whatever order the pages arrived in.
func sortMatches(m []PermitSearchRecord) {
	sort.Slice(m, func(i, j int) bool {
		if m[i].AddnID != m[j].AddnID {
			return m[i].AddnID < m[j].AddnID
		}
		return m[i].RegNumber < m[j].RegNumber
	})
}

// JoinStats summarises a join, for the run manifest.
type JoinStats struct {
	// Applications is how many NSR rows went in.
	Applications int `json:"applications"`
	// MatchedRN, MatchedCN and Unmatched partition them.
	MatchedRN int `json:"matched_rn"`
	MatchedCN int `json:"matched_cn"`
	Unmatched int `json:"unmatched"`
	// Geocoded is how many ended up with coordinates, which is the number that
	// actually matters: it is the count of projects that can go on a map.
	Geocoded int `json:"geocoded"`
}

// Stats summarises a join result.
func Stats(links []LinkedProject) JoinStats {
	var s JoinStats
	s.Applications = len(links)
	for _, l := range links {
		switch l.MatchedBy {
		case MatchRN:
			s.MatchedRN++
		case MatchCN:
			s.MatchedCN++
		default:
			s.Unmatched++
		}
		if l.HasCoordinates {
			s.Geocoded++
		}
	}
	return s
}

// LinkOptions carries what [WriteLinked] needs beyond the records.
type LinkOptions struct {
	// Store receives the emitted record batches.
	Store records.ObjectPutter
	// Log receives coverage warnings.
	Log core.Logger
	// SourceURL identifies what these records were derived from. Both inputs
	// have their own URLs, so this is conventionally the NSR query URL.
	SourceURL string
	// ArtifactKey identifies what this join derived from. A linked record is
	// the product of two artifacts rather than one, so there is no single
	// obviously-correct value; the NSR artifact key is the conventional choice.
	//
	// It is required, despite being weak provenance, because it is also what
	// [records.DiscriminatorFromKey] turns into the batch writer's part
	// discriminator. Two joins landing in one dt= partition without one would
	// both write part-0000 and the second would erase the first with no error —
	// see records.BatchConfig.Discriminator. Requiring it here means that
	// failure cannot be introduced by simply forgetting a field.
	//
	// It must be stable across replays and distinct per call: use an artifact
	// key, never a counter, a UUID or anything from the clock.
	ArtifactKey string
	// FetchedAt is the provenance timestamp and the dt= partition.
	FetchedAt time.Time
	// SchemaVersion is stamped on every envelope. Zero means 1.
	SchemaVersion int
}

// WriteLinked emits linked records.
//
// ObservedAt is the NSR received date, which is the correct observation time
// for the joined fact: it is when the application was filed. Notably it is NOT
// [PermitSearchRecord.AffiliationBeginDate], which describes when a company
// became affiliated with a site and can predate or postdate the filing by
// years.
func WriteLinked(ctx context.Context, links []LinkedProject, opt LinkOptions) (core.Result, error) {
	if opt.Log == nil {
		opt.Log = nopLogger{}
	}
	// Refused rather than defaulted: an empty discriminator is exactly the
	// configuration in which a second WriteLinked into this partition would
	// silently destroy the first one's records, and there is no value this
	// function could invent that would be both stable across replays and
	// distinct per call.
	disc := records.DiscriminatorFromKey(opt.ArtifactKey)
	if disc == "" {
		return core.Result{}, fmt.Errorf(
			"tceq: %s: LinkOptions.ArtifactKey is required: without it two joins into dt=%s "+
				"would both write part-0000 and the second would silently overwrite the first",
			LinkedDataset, opt.FetchedAt.UTC().Format("2006-01-02"))
	}
	b := records.Builder{
		Source:        Source,
		Dataset:       LinkedDataset,
		SourceURL:     opt.SourceURL,
		ArtifactKey:   opt.ArtifactKey,
		FetchedAt:     opt.FetchedAt,
		SchemaVersion: opt.SchemaVersion,
	}
	w, err := records.NewBatchWriter(opt.Store, records.BatchConfig{
		Source:        Source,
		Dataset:       LinkedDataset,
		Partition:     opt.FetchedAt,
		Discriminator: disc,
	})
	if err != nil {
		return core.Result{}, fmt.Errorf("tceq: %s: %w", LinkedDataset, err)
	}
	defer func() { _ = w.Close(ctx) }()

	for _, l := range links {
		env, err := b.Envelope(l.NaturalKey(), l.Application.ReceivedDate, l)
		if err != nil {
			return core.Result{}, fmt.Errorf("tceq: %s: %s: %w", LinkedDataset, l.Application.PermitNumber, err)
		}
		if err := w.Write(ctx, env); err != nil {
			return core.Result{}, fmt.Errorf("tceq: %s: %s: %w", LinkedDataset, l.Application.PermitNumber, err)
		}
	}
	if err := w.Close(ctx); err != nil {
		return core.Result{}, fmt.Errorf("tceq: %s: close: %w", LinkedDataset, err)
	}

	st := Stats(links)
	if st.MatchedCN > 0 {
		opt.Log.Info("tceq join: CN fallback leg matched — opCnNumber is now populated", "count", st.MatchedCN)
	}
	if st.Unmatched > 0 {
		opt.Log.Warn("tceq join: applications with no permit-search match",
			"unmatched", st.Unmatched, "of", st.Applications)
	}
	return core.Result{
		RecordKeys:  w.Keys(),
		RecordCount: w.Count(),
		Notes: fmt.Sprintf("linked: %d applications, %d matched by RN, %d by CN, %d unmatched, %d geocoded",
			st.Applications, st.MatchedRN, st.MatchedCN, st.Unmatched, st.Geocoded),
	}, nil
}
