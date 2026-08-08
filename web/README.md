# Svelte + TS + Vite

## Unified application workflow

From the repository root, run `make dev` and open
`http://localhost:5173`. Vite serves the Svelte app with HMR and proxies
`/graphql` and `/health` to the local Go server on port 8080. Set
`GO_APP_URL` before starting Vite to use a different Go server URL.

`scripts/build.sh` creates the production Svelte bundle first, copies it into
the Go embed tree, runs the Go checks, and compiles the Lambda artifacts. It is
the canonical local and CI build and does not require `make`; `make build` is
an optional convenience wrapper. The resulting API binary serves the frontend
and backend from one origin in production.

## Routes

Client-side routing lives in `src/lib/router.svelte.ts` (plain pushState; the
Go webapp and Vite both fall back to `index.html`, so clean paths work in
both environments):

- `/` — TX Radar live map (`src/lib/radar/RadarHome.svelte`)
- `/radar/project/:id` — stitched project story: source timeline, entity
  resolution, stage inference with evidence (`src/lib/detail/`)
- `/meet` — the joined view: person × live project × meeting moment
  (`src/lib/meet/`)

## Data contract

Pages fetch static JSON shaped exactly like GraphQL responses, so the later
swap to a real GraphQL API is a fetch-URL change. The query each file mirrors
is checked in under `graphql/`:

| URL | Query document | Curation |
|---|---|---|
| `/page-data.json` | (map page) | `build-page-data.mjs` pipeline |
| `/data/projects/<id>.json` | `graphql/project-detail-query.graphql` | hand-curated from the 2026-08-08 fetch-run records (ERCOT GIS, PUCT, TCEQ, EIA-860M, Comptroller, conferences) |
| `/data/meet.json` | `graphql/meet-query.graphql` | hand-curated real speaker↔developer joins from the same records |

Curated dossiers exist for: `thunder-bird-1`, `tolivar-phase-2`,
`cedar-bayou-5`, `fermi-matador`, `aurelius-2`, `kilby-bess`. Any other
project id falls back to a story synthesized from `/page-data.json`, so every
map project's "Full story" link works.

All facts in the curated files come from real records in
`tmp/energy-hackathon/crawler/fetch-20260808/`; provenance is labeled
STATED vs INFERRED with confidence, and cross-source contradictions (e.g.
ERCOT listing permits as not-obtained while TCEQ shows them issued) are
surfaced rather than smoothed over.
