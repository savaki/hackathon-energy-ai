# Candid Origination

**Live: https://candid-hackathon.mattho.dev**

An origination engine for Texas power projects. It pulls about a million public records from
twelve government and industry systems, works out which of those records describe the same
physical project, puts each project on a map with a development stage and a confidence level,
and connects every project to the people from that company who are speaking at an upcoming
energy conference.

Both halves of the brief, and the join between them.

| | |
|---|---|
| Records pulled | 923,039 across 33 datasets |
| Source systems | 12 |
| Projects on the map | 662 · 111.1 GW |
| Filings stitched into project timelines | 1,214 |
| Speakers · sessions · companies | 1,313 · 708 · 818 |
| Connections in the graph | 137,577 |
| People matched to a live project | 141 |
| Rebuild cadence | hourly, on a schedule, with two publish gates |

---

## What it does

| Route | What you get |
|---|---|
| `/` | The radar. Every project as a dot, sized by capacity, coloured by stage. Filter by lens (gas-to-power, data centre, storage, renewables), by stage, or by project name or filing LLC. |
| `/radar/project/:id` | One project's whole story — every name it files under, a timeline stitched across sources, and a link to each underlying document. |
| `/signal` | The conference calendar, grouped by month, with a parse status per event. |
| `/meet` | The join. People speaking soon, next to a live project their company owns, ranked by how good the conversation would be right now. |
| `/watching` | Projects you've starred, flagged when newer filings land. |

Start at [Cedar Bayou 5](https://candid-hackathon.mattho.dev/radar/project/cedar-bayou-5). It is
one project filed under four different names at four agencies, and it is the clearest thing in
the build.

## Sources

All public. Counts are from the weekend's crawl.

| Source | What we take | Records |
|---|---|---|
| Railroad Commission of Texas | Pipeline systems, drilling permits | 492,575 |
| FERC | Ownership graph (market-based rate + Form 556), company registry, QF facilities | 337,657 |
| ERCOT | GIS interconnection queue, monthly deltas, commissioning, MORA resource adequacy | 39,255 |
| City of Austin | Commercial building permits | 31,406 |
| Texas Comptroller | Ch.312 abatements and reinvestment zones, Ch.380 agreements, JETI | 8,000 |
| PUCT | Interconnection agreements, daily filings, dockets | 5,722 |
| County commissioners' courts | Meeting agendas and items, via Legistar | 2,864 |
| Conference agendas | Events, sessions, speakers | 2,389 |
| TCEQ | Air permit applications, central registry | 2,230 |
| EIA-860M | Planned generator file | 539 |
| SEC full-text search | Filings naming specific projects | 282 |
| OEM and EPC press | Equipment orders, award announcements | 120 |

---

## How it's built

Four components, each in its own directory. The corpus itself is not in the repo — it is about a
gigabyte — but everything that produces or consumes it is.

```
crawler/     Go. Fetches every source, normalizes to JSONL records.        81k lines, 12 adapters
extract/     Python + prompts. LLM extraction to a canonical schema,       16 prompts, 3-layer
             and the validation harness that checks the output.            validator
pipeline/    Python. Entity resolution, the ownership graph, the           build_graph → build_*
             project↔people join, and the site payloads.
lambda/      Go. Serves the SPA and GraphQL, reads payloads from S3.       go vet + go test in CI
web/         Svelte 5 + Mapbox front end.
infra/       CloudFormation for both stacks.
```

```
  crawler/  ──fetch──▶  raw artifacts + normalized JSONL  ──▶  S3
                                                                │
  extract/  ──LLM──▶  canonical signals ──validate──▶ 0 ungrounded
                                                                │
  pipeline/ ─▶ build_graph ─▶ build_deeplinks ─▶ build_pagedata ─▶ build_meet/calendar/corpus
                     │                                          │
              entity resolution                          web/public/*.json
              ownership graph                                   │
              project↔people join                               ▼
                                                     Go Lambda serves the SPA,
                                                     reading payloads from S3
```

### The crawler

`crawler/` is a Go module with one adapter per source system under `internal/sources/`. Each
adapter knows how to page its source, how to turn a response into records, and what its durable
keys are. Everything lands in a common envelope — `record_id` (a content hash), `source`,
`dataset`, `source_url`, `artifact_key`, `fetched_at`, `observed_at`, `content_hash`,
`schema_version`, `payload` — so downstream code never needs to know which system a record came
from. Raw responses are kept alongside the parsed records, which is what makes every claim on
the site traceable back to a document.

The corpus is 923,039 records across 33 datasets. `crawler/NOTES-*.md` are the working notes per
source family, including the parts of each system that fought back.

### The extraction layer

`extract/` turns messy records into a canonical shape. Sixteen prompts, one per dataset family,
each pointed at `canonical-schema.md`. The schema's central rule is that **a signal is not a
project**: extraction never guesses at cross-source identity, it only emits the keys that make
joining possible later. That separation is what keeps entity resolution honest, because the model
never gets to decide that two filings are the same thing.

### The pipeline

`pipeline/` builds the graph and every payload the site reads. `build_graph.py` does entity
resolution and the join; `build_pagedata.py`, `build_meet.py`, `build_calendar.py` and
`build_corpus.py` emit the JSON the front end fetches. `guard.py` is the safety gate. `run.sh` is
what the scheduled container executes.

### Infrastructure

Two deliberately separate CloudFormation stacks.

**The application stack** (`infra/cloudformation.template`): S3 data bucket, DynamoDB tables for
projects and watches, an IAM role, one Go Lambda on arm64, an HTTP API, an ACM certificate, and
Route 53 records. CI builds the web app, runs `go vet` and `go test`, cross-compiles the Lambda,
and uploads the artifact, which triggers the stack update.

**The pipeline stack** (`infra/pipeline-schedule.template`, deployed by
`scripts/deploy-pipeline.sh`): its own VPC, ECR repository, ECS Fargate cluster, task definition,
and an EventBridge schedule. It shares only the data bucket with the application stack, and
writes under its own prefixes.

### The site rebuilds itself every hour

An EventBridge schedule fires a Fargate task every hour. The task syncs the corpus down from S3,
runs the builders, and publishes the payloads back to `s3://…--data/site/`, where the Lambda
picks them up on the next request. Because the Lambda reads from S3 with the embedded build as a
fallback, refreshing data never requires a deploy.

Two gates stand between a bad run and the live site, both in `pipeline/guard.py`:

1. **Inputs complete.** A partial `aws s3 sync` does not fail — missing objects are not an
   error — so the run verifies the synced tree is whole before anything downstream can overwrite
   live data.
2. **Payloads sane against live.** Rebuilt payloads are compared against the copies currently in
   S3, and the run aborts if any has fallen below 80% of the live record count. A collapse like
   that means a source went dark or a build degraded, and publishing it would replace a working
   site with the hole.

Both gates exit non-zero, so `run.sh` aborts before the publish step and whatever is already in
S3 stays untouched. A stale site is recoverable; a site overwritten by the output of a
half-finished fetch is not.

The core chain (`build_graph` → `build_deeplinks` → `build_pagedata`) is order-dependent and a
failure there is fatal. Every other `build_*.py` is found by glob and run best-effort, so one
broken builder cannot stop the payloads that did build from shipping, and adding a builder needs
no change to `run.sh`.

---

## How the correlation works

This is the hard part of the brief and the part worth reading the code for
(`pipeline/build_graph.py`). One project appears in every source under a different name. Cedar
Bayou 5 is *Cedar Bayou 5 LLC* at the EIA, *NRG Cedar Bayou 5 LLC* at the PUCT, *NRG Texas Power
LLC* on the air permit, and *Project Moonshot* in the county tax file.

Correlation runs in four stages, deterministic evidence first.

### 1. Blocking

Comparing 8,000 observations pairwise is 32 million comparisons, most of them absurd. Instead
every observation is bucketed by three keys, and only observations sharing a bucket are ever
compared:

- **county**
- **normalized company name** — lowercased, punctuation stripped, corporate suffixes (`llc`,
  `inc`, `corp`, `lp`, `holdings`…) removed
- **interconnection request code** — `08INR0019` and friends, extracted by regex, with the phase
  letter stripped for bucketing

Buckets larger than 400 are skipped as degenerate. Pairs from the same dataset are never
compared, because the goal is cross-source correlation.

### 2. Scoring

Each candidate pair is scored on independent signals:

| Signal | Weight |
|---|---|
| Same interconnection request code | +5 |
| Two or more shared name tokens | +3 |
| One shared name token | +1 |
| Same county | +2 |
| Same normalized company | +2 |
| Capacity within 12% | +2 |
| Capacity differs by more than 3× | −2 |
| Same technology | +1 |

Name tokens are compared after dropping generic words (`solar`, `energy`, `project`, `texas`,
`center`, roman numerals, unit numbers) so *Ranger Creek Solar* and *Ranger Creek Wind* still
share a real token while *Solar Project I* and *Solar Project II* share nothing meaningful.

A score of **6 or more merges automatically**. **3 to 5 is ambiguous** and goes to adjudication.
Below 3 is not a candidate.

### 3. Adjudication, with a corroboration requirement

Ambiguous pairs are split into slices and judged by parallel LLM agents, each given both
observations and asked whether they describe the same physical asset. A verdict only counts if
**confidence ≥ 0.7 and the pair independently carries hard evidence** — two or more shared name
tokens, a shared company, or a shared interconnection code.

That corroboration rule exists because of a real failure. An earlier pass let same-county plus
same-technology merge on the model's say-so, and it quietly merged neighbouring solar farms —
*Rock N' Roll* BESS with *DAMON BESS 2*, both in Brazoria County. Requiring name or company
evidence killed those. Of the merges the models proposed, **553 survived and 2,204 pairs remain
deliberately unmerged.**

### 4. Clustering and reconciliation

Surviving merges are unioned with a union-find structure, along with one deterministic rule:
**identical project name in the same county and state is the same project.** That rule matters
more than it sounds, because EIA-860M publishes one row per generator — Fermi America's Matador
campus arrives as 157 identically named rows. Without it they stay split and, since a project id
hashes name and county, all 157 collide onto one id.

Each cluster then reconciles its members:

- **Capacity.** Identically named rows within one source are generator units and are summed.
  Anything else — differently named members, or a second source describing the same plant — is a
  redundant view, so the largest single account wins. Matador reads 11,679 MW because 157 unit
  rows sum; it does not also add ERCOT's account of the same plant.
- **Stage.** The furthest-along claim among members whose confidence clears 0.5, on the ladder
  concept → FEL-1 → FEL-2 → FEED → IA signed → FID → construction → COD. Each source's status
  language maps to a stage and a confidence — ERCOT's *"SS Completed, FIS Started, No IA"* is
  FEED at 0.6, an executed interconnection agreement at the PUCT is IA-signed at 0.85.
- **Names.** The best display name wins; every other name becomes an alias, which is what the
  project page shows.
- **Provenance.** The cluster keeps every member record id, so each timeline entry links to the
  document behind it.

### Companies, and the ownership graph

Correlating projects to *people* is a second problem, because project companies are
special-purpose entities. Myrtle Solar LLC does not mention Dominion anywhere in its filings.

FERC's market-based rate filings publish an ownership graph — 286,492 edges of upstream
ownership, direct ownership, affiliation, and company-to-generating-asset links, with normalized
keys already computed. We keep the edges touching a company that appears in our projects or our
speakers and close upward three hops, which leaves **119,517 edges**.

A speaker is then joined to a project three ways:

1. **Direct company match.** The easy case. On its own it found **nine people**.
2. **Verified corporate alias.** 19 hand-checked pairs where a brand and a legal entity differ —
   Vistra and Luminant, bp and Lightsource, Sempra and Port Arthur LNG, RWE Supply & Trading and
   RWE Clean Energy. Checked against public filings, and one plausible pair (Blue Jay Solar and
   Avangrid) was thrown out because that project belongs to Enel.
3. **Ownership walk.** From the speaker's company, walk down the FERC graph up to three hops
   looking for a subsidiary that holds a Texas project.

Together those take nine people to **141**, each row carrying the path that produced it, so the
join is auditable rather than asserted.

---

## How we check the output

Four layers, running at different times.

### 1. Extraction validation — `extract/validate.py`

Three checks in increasing order of what they tell you:

- **Shape.** The result parses, has exactly one entry per input record, carries required keys
  and no unexpected ones. It also enforces a *thin reject* rule: a record marked irrelevant may
  carry only `relevant`, `reject_reason`, `provenance` and `secondary_signals`. Earlier runs
  diverged here, and one stamped a development stage onto a golf-cart retailer.
- **Enums.** Every enumerated field holds a value the schema defines — stage ladder, technology,
  confidence, counterparty role, ICP band. Dates must be `YYYY-MM-DD` or null, with sentinel
  dates (`0001-…`, `2078-12-31`) and empty strings rejected.
- **Grounding.** The expensive one, and the reason the rest works. Every extracted string that
  claims to come from the source must actually appear in the source, after normalizing case,
  punctuation and corporate suffixes. Capacity gets a numeric check against raw scalars with a
  word-boundary regex, so 20 cannot ground against 2019 nor 5.5 against 15.5.

Grounding applies to copied fields only. Fields the prompt asks the model to *compose* —
evidence, rationale, reject reasons — are prose and exempt. A dataset-level allowlist lets
facts that belong to the dataset rather than the row (Austin permits are in Travis County) pass
without loosening grounding anywhere else.

A hallucinated county is worse than a null, because entity resolution will happily join on a
fabrication and merge two unrelated projects. Grounding is what stops that.

**Current state: 18 result files, 201 records, 127 kept — 0 issues and 0 ungrounded fields.**

### 2. Regression between rounds — `extract/compare.py`

Diffs a previous snapshot against the current one over the same inputs, so every delta is
attributable to a prompt change rather than data variance. It tracks records, rejects, fat
rejects, null stages, sentinel dates, empty strings, and kept rows with no location at all.
`coverage.py` reports per-field fill rates, which is how you tell a prompt improvement from a
prompt that just started emitting nulls.

### 3. Schema invariants in the service — `lambda/internal/fetchpipeline/evaluator.go`

The Go evaluator constrains the model to a structured output schema and enforces invariants the
schema alone cannot: a relevant signal must carry a canonical name, an irrelevant one must carry
a reject reason. `evaluator_test.go` covers those paths against a faked model, so the checks are
tested without spending tokens. `lambda/cmd/eval-smoke` runs a single record end to end against
the real model, which is a wiring smoke test rather than an eval.

### 4. Publish gates at runtime — `pipeline/guard.py`

The two gates described above, which are the only checks that run on every scheduled rebuild.
They do not judge whether the data is *good*; they judge whether it is *complete and not
collapsed*, and refuse to publish otherwise.

Beyond those, `go vet` and `go test ./...` run in CI over the service, and the crawler carries
104 test files of its own.

---

## Running it

```sh
# Rebuild the graph and every payload from the corpus (~1 min)
python3 pipeline/build_deeplinks.py   # human-viewable document URL per record
python3 pipeline/build_graph.py       # entity resolution, ownership graph, join
python3 pipeline/build_pagedata.py    # writes web/public payloads

# Front end
cd web && npm install && npm run dev

# Validate an extraction round
cd extract && python3 validate.py && python3 coverage.py

# Deploy the hourly pipeline (idempotent)
ENV=dev scripts/deploy-pipeline.sh
```

`pipeline/AGENTS.md` documents the data contract each builder reads and writes.

---

## What this does not do

- **The watchlist saves and flags; it does not notify.** Starring a project persists it and marks
  it when filings arrive that are newer than the star. There is no email or push anywhere.
- **The hourly job rebuilds; it does not re-crawl.** It regenerates everything from the corpus in
  S3. Fetching fresh records from ERCOT and the rest is still started by hand, so "hourly" means
  the site reflects the newest corpus within the hour, not that ERCOT is scraped hourly.
- **The LLM adjudications are produced offline.** Merge verdicts, company aliases and the "why
  this matters" lines are generated separately and synced into the pipeline's inputs. New records
  flow through the deterministic path on their own and only benefit from adjudication after the
  next offline pass.
- **Track 2's outreach sequences and funnel are not built.** The screen designs are in
  `designs/`, and `/meet` already carries what a sequence needs — days until you are in the same
  room, and a specific reason to open with — but the campaign and funnel views do not exist.
- **Six projects have hand-built dossiers.** The other 656 generate a thinner page from the radar
  data.
- **Only six projects reach three source systems.** PUCT filings often carry no county and TCEQ
  files under plant names that do not match queue names, which makes those records harder to join
  than the rest.
- **Texas-first on the map.** The national data still earns its place: FERC's ownership graph is
  nationwide, and it is what connects a Texas project LLC to a parent whose people speak anywhere.

## What another week buys

1. **Interconnection request codes out of PUCT filing text, and TCEQ permits matched by
   coordinates.** These are the two joins that would take most projects from two source systems
   to four or five, and they are the direct fix for the limitation above.
2. **Earnings call transcripts and project-finance news** — the signals that actually mark a
   final investment decision, which we currently infer from ERCOT's financial-security flags.
3. **ERCOT RIOO**, for interconnection requests that never reach the monthly GIS report.
4. **The outreach sequence and funnel** from Track 2's second job, anchored to the conference
   date already on every row.
5. **Move the crawl onto the hourly task** so the corpus refreshes on the same schedule the
   rebuild already runs on, and fold the LLM adjudication in behind it.
