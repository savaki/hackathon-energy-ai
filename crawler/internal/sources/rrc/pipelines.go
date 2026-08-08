package rrc

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// tpmsOutFields is the attribute projection every TPMS query requests.
// Geometry is deliberately excluded: the polyline vertices are megabytes per
// page and the origination signal is in the attributes (operator, commodity,
// county, T-4 permit, modification date).
const tpmsOutFields = "TPMS_ID,T4PERMIT,OPER_NM,P5_NUM,SYS_NM,SUBSYS_NM,COMMODITY1,CMDTY_DESC,DIAMETER,STATUS_CD,SYSTYPE,COUNTY,INTERSTATE,COM_CARRIER,ALBERS_MILES,MODDATE,PIPELINE_PERMIT_ID,SYSTEM_ID,SUBSYSTEM_ID,SEGMENT_ID"

// Defaults for [PipelinesConfig].
const (
	// TPMSPageSize matches the layer's maxRecordCount (verified 1000).
	TPMSPageSize = 1000
	// TPMSMaxPagesPerJob bounds one fetch job. The full layer held 492,329
	// segments on 2026-08-08, i.e. ~493 pages; capping a job and enqueueing a
	// continuation keeps the backfill queue-native instead of one marathon
	// invocation.
	TPMSMaxPagesPerJob = 10
	// tpmsCheckpointOverlap is subtracted from the stored cursor when building
	// the incremental where clause. MODDATE's zone is not documented, so a day
	// of overlap trades a few re-emitted (upserting) records for never missing
	// an edit.
	tpmsCheckpointOverlap = 24 * time.Hour
)

// PipelinesConfig configures a [PipelinesCrawler]. The zero value is the
// verified production configuration.
type PipelinesConfig struct {
	// QueryURL overrides [DefaultTPMSQueryURL].
	QueryURL string
	// PageSize overrides [TPMSPageSize].
	PageSize int
	// MaxPagesPerJob overrides [TPMSMaxPagesPerJob].
	MaxPagesPerJob int
	// Where overrides the discovery-built where clause (backfill vs
	// incremental). Rarely needed outside tests.
	Where string
}

// PipelinesCrawler ingests the TPMS pipeline-segment layer. It is stateless
// and safe for concurrent use.
type PipelinesCrawler struct {
	queryURL string
	pageSize int
	maxPages int
	where    string
}

var _ core.Crawler = (*PipelinesCrawler)(nil)

// NewPipelines returns a crawler configured by cfg, falling back to the
// documented defaults for absent values.
func NewPipelines(cfg PipelinesConfig) *PipelinesCrawler {
	c := &PipelinesCrawler{
		queryURL: cfg.QueryURL,
		pageSize: cfg.PageSize,
		maxPages: cfg.MaxPagesPerJob,
		where:    cfg.Where,
	}
	if c.queryURL == "" {
		c.queryURL = DefaultTPMSQueryURL
	}
	if c.pageSize <= 0 {
		c.pageSize = TPMSPageSize
	}
	if c.maxPages <= 0 {
		c.maxPages = TPMSMaxPagesPerJob
	}
	return c
}

// Name returns the registry key, "rrc.pipelines".
func (c *PipelinesCrawler) Name() string { return PipelinesName }

// Seeds returns the single discovery job that starts a crawl.
func (c *PipelinesCrawler) Seeds() []core.Job {
	return []core.Job{c.job(core.KindDiscover, nil)}
}

// Handle executes one job.
func (c *PipelinesCrawler) Handle(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	switch job.Kind {
	case core.KindDiscover:
		return c.discover(ctx, job, deps)
	case core.KindFetch:
		return c.fetch(ctx, job, deps)
	case core.KindParse:
		return c.parse(ctx, job, deps)
	default:
		return core.Result{}, fmt.Errorf("rrc.pipelines: unsupported job kind %q", job.Kind)
	}
}

// pipelinesCheckpoint persists the incremental cursor: the greatest MODDATE
// observed, in epoch milliseconds as the layer serves it.
type pipelinesCheckpoint struct {
	Version       int   `json:"version"`
	MaxModDateMS  int64 `json:"max_moddate_ms,omitempty"`
	TotalObserved int   `json:"total_observed,omitempty"`
}

// discover builds the where clause from the checkpoint and enqueues the first
// fetch. First run is a full backfill (1=1); later runs ask only for segments
// the RRC edited since the cursor, minus a day of overlap.
func (c *PipelinesCrawler) discover(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	where := c.where
	if where == "" {
		cp, err := c.loadCheckpoint(ctx, deps)
		if err != nil {
			return core.Result{}, err
		}
		where = "1=1"
		if cp.MaxModDateMS > 0 && job.Params[ParamForce] != "true" {
			since := time.UnixMilli(cp.MaxModDateMS).UTC().Add(-tpmsCheckpointOverlap)
			where = fmt.Sprintf("MODDATE >= TIMESTAMP '%s'", since.Format("2006-01-02 15:04:05"))
		}
	}
	params := map[string]string{
		ParamWhere:  where,
		ParamOffset: "0",
	}
	return core.Result{
		NextJobs: []core.Job{c.job(core.KindFetch, params)},
		Notes:    fmt.Sprintf("enqueued TPMS fetch where %q", where),
	}, nil
}

// tpmsResponse is the subset of an ArcGIS query response this crawler reads.
// ArcGIS reports errors as 200s with an error object, so that shape is
// decoded too.
type tpmsResponse struct {
	Features []struct {
		Attributes map[string]any `json:"attributes"`
	} `json:"features"`
	ExceededTransferLimit bool `json:"exceededTransferLimit"`
	Error                 *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// fetch pulls up to maxPages pages from the layer, stores each page verbatim
// and enqueues one parse per page. When the layer reports more data, a
// continuation fetch job is enqueued instead of looping forever, so a full
// backfill is many bounded jobs rather than one unbounded one.
func (c *PipelinesCrawler) fetch(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	where := job.Params[ParamWhere]
	if where == "" {
		where = "1=1"
	}
	offset, _ := strconv.Atoi(job.Params[ParamOffset])
	if offset < 0 {
		offset = 0
	}

	var (
		artifacts []string
		next      []core.Job
		rows      int
	)
	for page := 0; page < c.maxPages; page++ {
		u := c.pageURL(where, offset)
		// No ConditionalKey here: the layer serves no validators (verified
		// 2026-08-08), and a hypothetical 304 on one offset page would be
		// indistinguishable from "result set ended" without extra state.
		// Change detection rides on the MODDATE cursor instead.
		resp, err := deps.HTTP.Do(ctx, core.Request{URL: u})
		if err != nil {
			return core.Result{}, fmt.Errorf("rrc.pipelines: querying TPMS offset %d: %w", offset, err)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return core.Result{}, fmt.Errorf("rrc.pipelines: TPMS offset %d: status %d", offset, resp.StatusCode)
		}
		var decoded tpmsResponse
		if err := json.Unmarshal(resp.Body, &decoded); err != nil {
			return core.Result{}, fmt.Errorf("rrc.pipelines: decoding TPMS offset %d: %w", offset, err)
		}
		if decoded.Error != nil {
			return core.Result{}, fmt.Errorf("rrc.pipelines: TPMS offset %d: server error %d: %s",
				offset, decoded.Error.Code, decoded.Error.Message)
		}
		if len(decoded.Features) == 0 {
			break
		}

		fetchedAt := resp.FetchedAt
		if fetchedAt.IsZero() {
			fetchedAt = now(deps)
		}
		filename := fmt.Sprintf("tpms-offset-%07d.json", offset)
		key := artifactKey(DatasetPipelines, fetchedAt, resp.Body, filename)
		if _, err := storeArtifact(ctx, deps.Store, key, resp.Body, map[string]string{
			MetaSourceURL: u,
			MetaFetchedAt: fetchedAt.UTC().Format(time.RFC3339),
			MetaDataset:   DatasetPipelines,
			MetaFilename:  filename,
		}); err != nil {
			return core.Result{}, err
		}
		artifacts = append(artifacts, key)
		next = append(next, c.job(core.KindParse, map[string]string{
			ParamArtifactKey: key,
			ParamSourceURL:   u,
			ParamFetchedAt:   fetchedAt.UTC().Format(time.RFC3339),
		}))
		rows += len(decoded.Features)
		offset += len(decoded.Features)

		// exceededTransferLimit is the authoritative "more remains" signal; a
		// short page without it is the end of the result set.
		if !decoded.ExceededTransferLimit && len(decoded.Features) < c.pageSize {
			break
		}
		if page == c.maxPages-1 {
			next = append(next, c.job(core.KindFetch, map[string]string{
				ParamWhere:  where,
				ParamOffset: strconv.Itoa(offset),
			}))
		}
	}

	if rows == 0 {
		return core.Result{
			NotModified: true,
			Notes:       fmt.Sprintf("TPMS returned no segments for %q at offset %s", where, job.Params[ParamOffset]),
		}, nil
	}
	return core.Result{
		ArtifactKeys: artifacts,
		NextJobs:     next,
		Notes:        fmt.Sprintf("stored %d TPMS pages (%d segments) from offset %s", len(artifacts), rows, job.Params[ParamOffset]),
	}, nil
}

// pageURL builds one deterministic query URL. orderByFields pins a stable
// order so resultOffset pagination cannot skip or duplicate rows mid-crawl.
func (c *PipelinesCrawler) pageURL(where string, offset int) string {
	q := url.Values{
		"where":             {where},
		"outFields":         {tpmsOutFields},
		"returnGeometry":    {"false"},
		"orderByFields":     {"OBJECTID ASC"},
		"resultOffset":      {strconv.Itoa(offset)},
		"resultRecordCount": {strconv.Itoa(c.pageSize)},
		"f":                 {"json"},
	}
	return c.queryURL + "?" + q.Encode()
}

// parse decodes one stored TPMS page, emits one record per segment and
// advances the MODDATE cursor.
func (c *PipelinesCrawler) parse(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	key := job.Params[ParamArtifactKey]
	if key == "" {
		return core.Result{}, fmt.Errorf("rrc.pipelines: parse job has no %s param", ParamArtifactKey)
	}
	body, meta, err := loadArtifact(ctx, deps.Store, key)
	if err != nil {
		return core.Result{}, err
	}
	srcURL, fetchedAt, err := provenance(job, meta)
	if err != nil {
		return core.Result{}, err
	}

	var decoded tpmsResponse
	if err := json.Unmarshal(body, &decoded); err != nil {
		return core.Result{}, fmt.Errorf("rrc.pipelines: decoding artifact %s: %w", key, err)
	}
	if decoded.Error != nil {
		return core.Result{}, fmt.Errorf("rrc.pipelines: artifact %s is a stored server error: %s", key, decoded.Error.Message)
	}

	b := records.Builder{
		Source:        Source,
		Dataset:       DatasetPipelines,
		SourceURL:     srcURL,
		ArtifactKey:   key,
		FetchedAt:     fetchedAt,
		SchemaVersion: SchemaVersion,
	}
	w, err := records.NewBatchWriter(deps.Store, records.BatchConfig{
		Source:        Source,
		Dataset:       DatasetPipelines,
		Partition:     fetchedAt,
		Discriminator: records.DiscriminatorFromKey(key),
		Meta:          map[string]string{"artifact_key": key},
	})
	if err != nil {
		return core.Result{}, fmt.Errorf("rrc.pipelines: creating batch writer: %w", err)
	}
	defer w.Close(ctx) //nolint:errcheck // idempotent; the success path checks the error

	var maxMod int64
	for i, f := range decoded.Features {
		seg, ok := segmentFrom(f.Attributes)
		if !ok {
			logger(deps).Warn("rrc.pipelines: feature without TPMS_ID skipped", "artifact", key, "index", i)
			continue
		}
		if ms := seg.ModifiedAt.UnixMilli(); !seg.ModifiedAt.IsZero() && ms > maxMod {
			maxMod = ms
		}
		env, err := b.Envelope([]string{strconv.FormatInt(seg.TPMSID, 10)}, seg.ModifiedAt, seg)
		if err != nil {
			return core.Result{}, fmt.Errorf("rrc.pipelines: envelope for segment %d: %w", seg.TPMSID, err)
		}
		if err := w.Write(ctx, env); err != nil {
			return core.Result{}, fmt.Errorf("rrc.pipelines: writing segment %d: %w", seg.TPMSID, err)
		}
	}
	if err := w.Close(ctx); err != nil {
		return core.Result{}, fmt.Errorf("rrc.pipelines: finalising records: %w", err)
	}

	if err := c.advanceCheckpoint(ctx, deps, maxMod, w.Count()); err != nil {
		return core.Result{}, err
	}
	return core.Result{
		RecordKeys:  w.Keys(),
		RecordCount: w.Count(),
		Notes:       fmt.Sprintf("%d segments, cursor moddate %d", w.Count(), maxMod),
	}, nil
}

// segmentFrom converts one ArcGIS attribute map into a typed payload. String
// attributes are trimmed because the layer space-pads them ("AA "), and
// numbers arrive as float64 through encoding/json.
func segmentFrom(attrs map[string]any) (PipelineSegment, bool) {
	id := attrInt(attrs, "TPMS_ID")
	if id == 0 {
		return PipelineSegment{}, false
	}
	seg := PipelineSegment{
		TPMSID:           id,
		T4Permit:         attrString(attrs, "T4PERMIT"),
		OperatorName:     attrString(attrs, "OPER_NM"),
		P5Number:         attrString(attrs, "P5_NUM"),
		SystemName:       attrString(attrs, "SYS_NM"),
		SubsystemName:    attrString(attrs, "SUBSYS_NM"),
		Commodity:        attrString(attrs, "COMMODITY1"),
		CommodityDesc:    attrString(attrs, "CMDTY_DESC"),
		DiameterInches:   attrFloat(attrs, "DIAMETER"),
		StatusCode:       attrString(attrs, "STATUS_CD"),
		SystemType:       attrString(attrs, "SYSTYPE"),
		Interstate:       attrString(attrs, "INTERSTATE"),
		CommonCarrier:    attrString(attrs, "COM_CARRIER"),
		CountyCode:       attrString(attrs, "COUNTY"),
		Miles:            attrFloat(attrs, "ALBERS_MILES"),
		PipelinePermitID: attrInt(attrs, "PIPELINE_PERMIT_ID"),
		SystemID:         attrInt(attrs, "SYSTEM_ID"),
		SubsystemID:      attrInt(attrs, "SUBSYSTEM_ID"),
		SegmentID:        attrInt(attrs, "SEGMENT_ID"),
	}
	if ms := attrInt(attrs, "MODDATE"); ms > 0 {
		seg.ModifiedAt = time.UnixMilli(ms).UTC()
	}
	return seg, true
}

func attrString(attrs map[string]any, key string) string {
	s, _ := attrs[key].(string)
	return strings.TrimSpace(s)
}

func attrFloat(attrs map[string]any, key string) float64 {
	f, _ := attrs[key].(float64)
	return f
}

func attrInt(attrs map[string]any, key string) int64 {
	switch v := attrs[key].(type) {
	case float64:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}

// advanceCheckpoint moves the MODDATE cursor forward, never backward: parse
// jobs for different pages complete in any order, and an older page must not
// rewind the cursor a newer one already advanced.
func (c *PipelinesCrawler) advanceCheckpoint(ctx context.Context, deps core.Deps, maxMod int64, emitted int) error {
	if deps.State == nil || maxMod == 0 {
		return nil
	}
	cp, err := c.loadCheckpoint(ctx, deps)
	if err != nil {
		return err
	}
	if maxMod <= cp.MaxModDateMS {
		return nil
	}
	cp.Version = 1
	cp.MaxModDateMS = maxMod
	cp.TotalObserved += emitted
	encoded, err := json.Marshal(cp)
	if err != nil {
		return fmt.Errorf("rrc.pipelines: encoding checkpoint: %w", err)
	}
	if err := deps.State.PutCheckpoint(ctx, PipelinesName, encoded); err != nil {
		return fmt.Errorf("rrc.pipelines: saving checkpoint: %w", err)
	}
	return nil
}

func (c *PipelinesCrawler) loadCheckpoint(ctx context.Context, deps core.Deps) (pipelinesCheckpoint, error) {
	if deps.State == nil {
		return pipelinesCheckpoint{Version: 1}, nil
	}
	raw, err := deps.State.GetCheckpoint(ctx, PipelinesName)
	if err != nil {
		return pipelinesCheckpoint{}, fmt.Errorf("rrc.pipelines: loading checkpoint: %w", err)
	}
	if len(raw) == 0 {
		return pipelinesCheckpoint{Version: 1}, nil
	}
	var cp pipelinesCheckpoint
	if err := json.Unmarshal(raw, &cp); err != nil {
		return pipelinesCheckpoint{}, fmt.Errorf("rrc.pipelines: decoding checkpoint: %w", err)
	}
	return cp, nil
}

func (c *PipelinesCrawler) job(kind core.JobKind, params map[string]string) core.Job {
	return core.Job{
		ID:     jobID(PipelinesName, kind, params),
		Source: PipelinesName,
		Kind:   kind,
		Params: params,
	}
}
