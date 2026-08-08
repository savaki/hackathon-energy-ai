package ercot

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/fetch"
)

// Object metadata keys written alongside a captured artifact.
//
// Lowercase ASCII throughout: S3 user metadata is case-insensitive and
// ASCII-only, and NOTES-adapters.md requires the local sidecar to use the same
// shape so the two stores cannot disagree.
const (
	MetaSourceURL       = "source_url"
	MetaFetchedAt       = "fetched_at"
	MetaDocID           = "doc_id"
	MetaPublishDate     = "publish_date"
	MetaPeriod          = "period"
	MetaFriendlyName    = "friendly_name"
	MetaConstructedName = "constructed_name"
	MetaReportTypeID    = "report_type_id"
	MetaContentSHA256   = "content_sha256"
	MetaContentLength   = "content_length"
	// MetaIngestMode records whether the bytes arrived from the drop directory
	// or over the network, so an audit can tell a manual capture from an
	// automated one.
	MetaIngestMode = "ingest_mode"
)

// ProductPageURL is the ERCOT page a person downloads the monthly workbook
// from. It is the human-facing provenance for a drop-ingested edition.
const ProductPageURL = "https://www.ercot.com/mp/data-products/data-product-details?id=NP3-233-CD"

// fetch acquires one edition and stores its bytes verbatim.
//
// Acquisition is either a read from the local drop directory (the default) or
// an HTTP download (network mode, disabled by default). Everything after the
// bytes arrive is identical.
//
// Nothing is parsed here. Capturing raw bytes before interpreting them is what
// makes a parser fix replayable against what we already hold, with no
// additional load on ERCOT, and it is the audit trail behind every claim the
// product makes.
func (c *Crawler) fetch(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	e, err := editionFromParams(job)
	if err != nil {
		return core.Result{}, err
	}
	lg := log(deps).With("source", Source, "job", job.ID, "doc_id", e.DocID, "period", e.Period.String())

	force := paramBool(job, ParamForce)
	noDiff := c.cfg.DisableDiff || paramBool(job, ParamNoDiff)

	if !force {
		stored, key, err := c.storedArtifact(ctx, deps, e)
		if err != nil {
			return core.Result{}, err
		}
		if stored {
			lg.Info("ercot artifact already captured, skipping download", "key", key)
			return core.Result{
				ArtifactKeys: []string{key},
				NextJobs:     []core.Job{snapshotParseJob(e, key, noDiff)},
				NotModified:  true,
				Notes:        "artifact already stored; re-queued parse only",
			}, nil
		}
	}

	body, sourceURL, fetchedAt, notModified, err := c.acquire(ctx, job, deps, e)
	if err != nil {
		return core.Result{}, err
	}
	if len(body) == 0 {
		return core.Result{}, fmt.Errorf("ercot: acquiring %s produced an empty body", e.FriendlyName)
	}
	// An HTML error page served with 200 is a real ERCOT failure mode, and a
	// dropped file may simply be the wrong file. Reject either here rather than
	// storing it and discovering the problem at parse time, because a stored
	// non-artifact looks exactly like a successful capture.
	if !looksLikeXLSX(body) {
		return core.Result{}, fmt.Errorf("ercot: %s yielded %d bytes that are not an xlsx (zip) archive; "+
			"the first bytes were %q", sourceURL, len(body), firstBytes(body, 64))
	}

	sum := contentSum(body)
	key := ArtifactKey(e, sum)
	if fetchedAt.IsZero() {
		fetchedAt = now(deps)
	}

	meta := map[string]string{
		MetaSourceURL:       sourceURL,
		MetaFetchedAt:       fetchedAt.UTC().Format(timeLayout),
		MetaDocID:           e.DocID,
		MetaPublishDate:     e.PublishDate.Format(timeLayout),
		MetaPeriod:          e.Period.String(),
		MetaFriendlyName:    e.FriendlyName,
		MetaConstructedName: e.ConstructedName,
		MetaReportTypeID:    ReportTypeID,
		MetaContentSHA256:   hex.EncodeToString(sum),
		MetaContentLength:   strconv.Itoa(len(body)),
		MetaIngestMode:      string(c.ingestMode(job)),
	}

	if err := deps.Store.Put(ctx, key, bytes.NewReader(body), meta); err != nil {
		return core.Result{}, fmt.Errorf("ercot: store artifact %q: %w", key, err)
	}
	lg.Info("ercot artifact captured", "key", key, "bytes", len(body),
		"sha256", meta[MetaContentSHA256], "ingest", meta[MetaIngestMode])

	return core.Result{
		ArtifactKeys: []string{key},
		NextJobs:     []core.Job{snapshotParseJob(e, key, noDiff)},
		NotModified:  notModified,
		Notes: fmt.Sprintf("captured %s (%d bytes) for period %s via %s",
			e.FriendlyName, len(body), e.Period, meta[MetaIngestMode]),
	}, nil
}

// acquire obtains an edition's bytes, from the drop directory or the network.
//
// It returns the bytes, the provenance string recorded as the record's
// SourceURL, when they were obtained, and whether the source reported no
// change.
func (c *Crawler) acquire(ctx context.Context, job core.Job, deps core.Deps, e Edition) (
	body []byte, sourceURL string, at time.Time, notModified bool, err error,
) {
	if path := strings.TrimSpace(job.Params[ParamDropPath]); path != "" {
		b, _, rerr := c.readDropFile(path)
		if rerr != nil {
			return nil, "", time.Time{}, false, rerr
		}
		// The provenance of a dropped file is the ERCOT product page a human
		// retrieved it from plus the filename they dropped. A record that cannot
		// name where it came from is not shippable.
		//
		// FetchedAt comes from the injected clock rather than the file's
		// modification time: it records when this system ingested the bytes,
		// which is what the audit trail means by "fetched".
		return b, DropProvenanceURL(filepath.Base(path)), now(deps), false, nil
	}

	if err := c.requireNetworkAllowed("download edition " + e.FriendlyName); err != nil {
		return nil, "", time.Time{}, false, err
	}
	if deps.HTTP == nil {
		return nil, "", time.Time{}, false, fmt.Errorf("ercot: core.Deps is missing HTTP, required for %q ingest", IngestNetwork)
	}
	dlURL := c.cfg.DownloadBase + url.QueryEscape(e.DocID)
	resp, derr := deps.HTTP.Do(ctx, core.Request{
		URL:                   dlURL,
		ConditionalKey:        "ercot.gis:doc:" + e.DocID,
		AllowRobotsDisallowed: c.cfg.AllowRobotsDisallowed,
	})
	if derr != nil {
		return nil, "", time.Time{}, false, c.wrapFetchErr("download edition "+e.FriendlyName, dlURL, derr)
	}
	final := resp.FinalURL
	if final == "" {
		final = dlURL
	}
	return resp.Body, final, resp.FetchedAt, resp.NotModified, nil
}

// DropProvenanceURL renders the provenance recorded for a manually downloaded
// edition: the ERCOT product page a person retrieves it from, plus the
// filename they dropped. It is a provenance statement, not a fetchable URL.
func DropProvenanceURL(filename string) string {
	return ProductPageURL + "#drop:" + filename
}

// editionFromParams reconstructs the edition a fetch job refers to.
//
// A DocID is required for a network fetch, because it is the only parameter the
// download endpoint takes. A drop-ingest job identifies its edition by file
// path instead and carries no DocID.
func editionFromParams(job core.Job) (Edition, error) {
	docID := strings.TrimSpace(job.Params[ParamDocID])
	dropPath := strings.TrimSpace(job.Params[ParamDropPath])
	if docID == "" && dropPath == "" {
		return Edition{}, fmt.Errorf("ercot: job %s needs either %q (network) or %q (drop ingest)",
			job.Kind, ParamDocID, ParamDropPath)
	}
	pub, err := paramTime(job, ParamPublishDate)
	if err != nil {
		return Edition{}, err
	}
	period, err := ParsePeriod(job.Params[ParamPeriod])
	if err != nil {
		return Edition{}, err
	}
	friendly := job.Params[ParamFriendlyName]
	if period.IsZero() {
		// Recover the period from the name when the param is absent, so a
		// hand-written job needs only the DocID, publish date and name.
		if p, rev, ok := parseFriendlyName(friendly); ok {
			period = p
			_ = rev
		}
	}
	if period.IsZero() {
		return Edition{}, fmt.Errorf("ercot: cannot determine the report period (params %q=%q, %q=%q, %q=%q)",
			ParamDocID, docID, ParamPeriod, job.Params[ParamPeriod], ParamFriendlyName, friendly)
	}
	_, revision, _ := parseFriendlyName(friendly)
	return Edition{
		DocID:           docID,
		ConstructedName: job.Params[ParamConstructedName],
		FriendlyName:    friendly,
		PublishDate:     pub,
		Period:          period,
		Extension:       "xlsx",
		ReportTypeID:    ReportTypeID,
		Revision:        revision,
	}, nil
}

// zipMagic is the local file header signature every .xlsx begins with; an xlsx
// is a zip archive.
var zipMagic = []byte{'P', 'K', 0x03, 0x04}

// looksLikeXLSX reports whether b starts with a zip local file header.
func looksLikeXLSX(b []byte) bool { return bytes.HasPrefix(b, zipMagic) }

// firstBytes renders a bounded, printable prefix of b for an error message.
func firstBytes(b []byte, n int) string {
	if len(b) > n {
		b = b[:n]
	}
	return string(b)
}

// isRobotsDenial reports whether err is the fetch layer refusing a path
// robots.txt disallows.
func isRobotsDenial(err error) bool { return errors.Is(err, fetch.ErrRobotsDisallowed) }
