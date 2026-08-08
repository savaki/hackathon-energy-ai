# Pipeline data contract — read this before touching anything

Working dir: `pipeline/` at repo root. All derived outputs land in `pipeline/out/`
**incrementally** — each file is valid on its own the moment it exists, so partial
progress is always usable. Check `pipeline/out/STATUS.json` for what's done.

## Inputs (read-only, do not modify)

All under `tmp/energy-hackathon/crawler/` (gitignored, local only):

1. **`fetch-20260808/active-projects/candidate-index.csv`** — 8,423 project
   observations, one row per source record. Columns:
   `source,dataset,record_id,project_name,company,state,county,capacity_mw,technology,status,activity_date,activity_confidence,selection_basis,source_url,observed_at,edition`.
   `record_id` is the sha256 envelope id joining back to the full record.
   17 dataset families (ercot/gis_*, ercot/mora_resources, puct/interconnection_agreement,
   eia.860m/generators_planned, ferc/form556_facility, tceq/permit_search,
   txcomptroller/ch312_abatements|ch380_agreements|jeti_agreements,
   counties/agenda_item, municipal/permits_commercial, rrc/drilling_permits,
   oempress/press_release, puct/daily_filing).

2. **`content/records/conferences/{event,session,speaker}/dt=*/*.jsonl.gz`** —
   gzipped JSONL. Envelope: `{record_id, source, dataset, source_url, artifact_key,
   fetched_at, observed_at, content_hash, schema_version, payload}`.
   - speaker payload: `{publisher, event_slug, speaker_id, name, job_title, company,
     bio, avatar_url, profile_url, session_count, moderator, updated_at}`.
     1,313 distinct (name,company) speakers, 840 distinct companies. Bios are rich
     (prior employers, named projects, portfolio sizes).
   - session payload: title, room, times, speaker refs. event payload: 9 events.

3. **`fetch-20260808/data/records/ferc/`** — the entity-resolution goldmine:
   - `ownership_edge/`: 286,492 edges. payload:
     `{owned, owner, owned_key, owner_key, kind, regime, cid, eia_plant_code,
     eia_generator_id, relationship_type, ...}`.
     `kind ∈ {upstream_ownership: 215k, direct_ownership: 46k, affiliation: 15k,
     generation_asset: 9.5k}`. `*_key` fields are pre-normalized (lowercase,
     corporate suffixes stripped) — join on these, never on display names.
   - `company/`: 6,432 FERC CID registrations `{organization_name, entity_key, cid, program}`.

4. **`tmp/energy-hackathon/extract/results/`** — 18 JSON files, 201 LLM-extracted
   signals (127 kept) in canonical-schema v3 (see `extract/canonical-schema.md`).
   High quality, small volume. Useful as gold examples for stage inference and for
   the 17 already-curated PUCT projects.

5. **Existing curated projects**: `web/scripts/build-page-data.mjs` — 17 hand-built
   projects with good aliases/timelines. Merge these in, don't drop them.

## Normalization conventions (must match across all writers)

- `company_key`: lowercase; strip `[.,()]`; drop tokens
  `llc|inc|corp|corporation|company|co|lp|ltd|limited|holdings|the`; collapse
  whitespace. This matches FERC's `owner_key`/`entity_key` style closely enough
  to join.
- Project ids: `prj_<8-hex>` (stable hash of canonical name + county).
  Observation refs use the source `record_id`.
- Stage ids (map contract, ordered): `concept, fel-1, fel-2, feed, ia-signed, fid,
  construction, cod`. Confidence is 0..1.
- Every derived edge/merge carries `match_basis` (machine-readable, e.g.
  `ferc_upstream_ownership`, `county+token+capacity`, `llm_adjudicated`) and,
  where possible, an evidence string or source quote.

## Outputs in `pipeline/out/` (shapes)

- `STATUS.json` — `{step, done: [...], updated_at}` heartbeat; check first.
- `observations.jsonl` — normalized candidate-index rows:
  `{record_id, source, dataset, project_name, company, company_key, county, state,
  capacity_mw, technology, status, activity_date, source_url, observed_at}`.
- `companies.json` — `{company_key: {name, sources: [...], cids: [...],
  parents: [{key, name, kind}], speaker_count, project_obs_count}}`.
- `company_edges.jsonl` — `{child_key, parent_key, kind, match_basis, evidence}`.
- `speakers.json` — `[{id, name, title, company, company_key, event_slug,
  sessions: [{title, when}], bio}]`.
- `merge_pairs.jsonl` — scored cross-source observation pairs:
  `{a_record_id, b_record_id, score, signals: [...], verdict: auto|ambiguous}`.
- `projects.json` — canonical merged projects:
  `{id, name, aliases[], project_type, capacity_mw, stage, stage_confidence,
  county, state, lat, lng, geo_basis, members: [record_id...], companies: [company_key...],
  match_basis[]}`.
- `ambiguous-slice-{0..7}.jsonl` — adjudication work slices (pair + both
  observations' context). `verdicts-slice-{n}.jsonl` — adjudicator output:
  `{a_record_id, b_record_id, verdict: merge|distinct|unsure, confidence, reason}`.
  `build_graph.py` re-reads all `verdicts*.jsonl` on each run and applies
  merge verdicts with confidence >= 0.7.
- `reasons.json` — `{"<speaker_id>|<project_id>": "why-now sentence"}`;
  merged into opportunities by `build_pagedata.py`.
- `opportunities.json` — the joined view:
  `{speaker_id, speaker_name, title, company, company_key, event_slug, session,
  project_id, project_name, stage, capacity_mw, county, path: [how the join was
  made, hop by hop], reason}` — `reason` filled by LLM step, may be null early.
- Final UI payloads (written last, always schema-conformant):
  - `web/public/page-data.json` — must validate against
    `designs/map-design/page-data.schema.json` (additionalProperties: false —
    do NOT add keys). TS contract: `web/src/lib/radar/types.ts`.
  - `web/public/origination-data.json` — joined-view feed; shape mirrors
    `opportunities.json` grouped by event, ranked.

## Refresh cycle

`/opt/homebrew/bin/python3.13 pipeline/build_graph.py && /opt/homebrew/bin/python3.13 pipeline/build_pagedata.py`
re-derives everything (≈1 min) and rewrites `web/public/page-data.json` +
`web/public/origination-data.json`. Safe to run any time; picks up whatever
verdicts/reasons exist.

## Rules for subagent workers

- Texas-first on the map: only projects with `state == TX` (or county in TX) get
  coordinates/stage buckets; national FERC/EIA data is still used for ownership
  and ER evidence.
- Never invent facts: any name/company/quote you emit must trace to an input
  record. Uncertain merges stay `ambiguous`, they do not become projects.
- Write outputs atomically (write to `<name>.tmp`, rename) so partial readers
  never see torn JSON.
- Use `/opt/homebrew/bin/python3.13` (system `python3` shim is broken on this box).
