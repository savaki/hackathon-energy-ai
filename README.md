# Candid Origination

**Live: https://candid-hackathon.mattho.dev**

An origination engine for Texas power projects. It pulls roughly a million public records
from twelve source systems, works out which records describe the same project, places those
projects on a map with a development stage and a confidence level, and then connects each
project to the people from that company who are speaking at an upcoming energy conference.

We went after both tracks in the brief and the join between them.

| | |
|---|---|
| Records pulled | 923,039 across 33 datasets |
| Source systems | 12 |
| Projects on the map | 662 · 111.1 GW |
| Filings stitched into project timelines | 1,214 |
| Speakers · sessions · companies | 1,313 · 708 · 818 |
| Connections in the graph | 137,577 |
| People matched to a live project | 141 |

## What's on the site

| Route | What it does |
|---|---|
| `/` | The radar. Every project as a dot, sized by capacity and coloured by stage. Filter by lens (gas-to-power, data centre, storage, renewables), by stage, or by project name or filing LLC. |
| `/radar/project/:id` | One project's whole story — every name it files under, the stitched timeline across sources, and a link to each underlying document. |
| `/signal` | The conference calendar, grouped by month, with an honest parse status per event. |
| `/meet` | The join. People speaking soon, next to a live project their company owns, ranked by how good the conversation would be now. |
| `/watching` | Projects you've starred, flagged when new filings land. |

## Sources

Everything is public. Records are counts from the weekend's crawl.

| Source | What we take from it | Records |
|---|---|---|
| Railroad Commission of Texas | Pipeline systems, drilling permits | 492,575 |
| FERC | Ownership graph (MBR + Form 556), company registry, QF facilities | 337,657 |
| ERCOT | GIS interconnection queue, monthly changes, commissioning, MORA resource adequacy | 39,255 |
| City of Austin | Commercial building permits | 31,406 |
| Texas Comptroller | Ch.312 abatements and reinvestment zones, Ch.380 agreements, JETI | 8,000 |
| PUCT | Interconnection agreements, daily filings, dockets | 5,722 |
| County commissioners' courts | Meeting agendas and agenda items (Harris, Dallas and others via Legistar) | 2,864 |
| Conference agendas | Events, sessions, speakers (Gastech, POWERGEN, DISTRIBUTECH, EGYPES, ADIPEC, AixEnergy) | 2,389 |
| TCEQ | Air permit applications and the central registry | 2,230 |
| EIA-860M | Planned generator file | 539 |
| SEC full-text search | Filings that name specific projects | 282 |
| OEM and EPC press | Equipment orders and award announcements | 120 |

## The hard part

**Entity resolution.** One project appears in each source under a different name. Cedar Bayou 5
is filed as *Cedar Bayou 5 LLC* at the EIA, *NRG Cedar Bayou 5 LLC* at the PUCT, *NRG Texas
Power LLC* on the air permit, and *Project Moonshot* in the county tax file. We resolve those
using hard evidence first — interconnection request codes, identical project names within a
county, site coordinates, and FERC ownership records — and only then let an LLM adjudicate
pairs that already carry one of those signals. Every merge stores the signals that justified
it. Where the evidence was thin we left the pair alone; 2,204 candidates are still unmerged.

Two specific things that fall out of this:

- EIA-860M publishes one row per generator, so Fermi America's Matador campus arrives as 157
  separate rows. We fold those into one project and sum the units, which is how it reads
  11,679 MW instead of 105 MW. Units sum within a source, but two sources describing the same
  plant do not get added together.
- Naive company-name matching connected nine speakers to projects. Resolving project LLCs up
  to their parents through 119,517 FERC ownership edges took that to 141.

**Stage inference.** Every project gets a stage on the concept → FEL-1 → FEL-2 → FEED →
IA signed → FID → construction → COD ladder, derived from the status language each source
uses, with a confidence value and the filings that justify the call kept alongside it.

**Grounding.** Everything the extractor emits has to trace back to its source record — copied
names, companies and capacities are checked against the raw payload, with numeric fields
matched on word boundaries so 20 can't ground against 2019. The current extraction run reports
zero ungrounded fields across 18 result files.

## How it runs

```
crawler (Go)  →  raw artifacts + normalized JSONL records
                        │
        pipeline/build_graph.py   entity resolution, ownership graph, project↔people join
        pipeline/build_pagedata.py   emits the site payloads
                        │
                 web/public/*.json  →  Svelte 5 + Mapbox front end
                        │
        Go Lambda serves the SPA and reads data from S3 at request time
```

Infrastructure is CloudFormation (`infra/cloudformation.template`): S3 data bucket, DynamoDB
for projects and watches, an IAM role, one Go Lambda on arm64, an HTTP API, an ACM certificate,
and Route 53 records for the domain. CI builds the web app, runs `go vet` and the tests,
cross-compiles the Lambda and uploads the artifact, which triggers the stack update.

Because the Lambda reads `page-data.json` and the other payloads from S3 with the embedded
build as a fallback, refreshing the data does not require a redeploy.

### The site rebuilds itself every hour

A second, deliberately separate stack (`infra/pipeline-schedule.template`, deployed by
`scripts/deploy-pipeline.sh`) runs the rebuild on a schedule. An EventBridge schedule fires an
ECS Fargate task every hour. The task syncs the crawler corpus down from S3, runs the builders,
and publishes the payloads back to `s3://…--data/site/`, where the Lambda picks them up on the
next request.

Two gates stand between a bad run and the live site, both in `pipeline/guard.py`:

1. **Inputs complete.** A partial `aws s3 sync` doesn't fail — missing objects aren't an error —
   so the run verifies the synced tree is whole before anything downstream can overwrite live data.
2. **Payloads sane against live.** The rebuilt payloads are compared with the copies currently
   in S3, and the run aborts if any has fallen below 80% of the live record count. A collapse
   like that means a source went dark or a build degraded, and publishing it would replace a
   working site with the hole.

Both gates exit non-zero, so `run.sh` aborts before the publish step and whatever is already in
S3 stays untouched. A stale site is recoverable; a site overwritten by the output of a
half-finished fetch is not.

The core chain (`build_graph` → `build_deeplinks` → `build_pagedata`) is order-dependent and a
failure there is fatal. Every other `build_*.py` is discovered by glob and run best-effort, so
one half-finished builder can't stop the payloads that did build from shipping — and adding a
new builder needs no change to `run.sh`.

Rebuild everything from the crawler corpus:

```sh
python3 pipeline/build_deeplinks.py   # document URLs per source record
python3 pipeline/build_graph.py       # resolution + graph, ~1 min
python3 pipeline/build_pagedata.py    # writes web/public payloads
```

Run the site locally with `cd web && npm install && npm run dev`.

## What's honest about this

- **The watchlist saves and flags; it does not notify.** Starring a project persists it and
  marks it when filings arrive that are newer than the star. There's no email or push.
- **The hourly job rebuilds; it does not re-crawl.** The scheduled task rebuilds the graph from
  the corpus already in S3 and republishes the site. Fetching fresh records from the source
  systems is still run by hand, so "hourly" means the site reflects the newest corpus within the
  hour, not that ERCOT is being re-scraped every hour.
- **The LLM adjudications are produced offline.** Merge verdicts, company aliases and the
  "why this matters" lines are generated separately and synced into the pipeline's inputs. The
  hourly run consumes them and never regenerates them, so new records flow through the
  deterministic path on their own and only benefit from adjudication after the next offline pass.
- **Track 2's outreach sequences and funnel are not built.** The screen designs are in
  `designs/`, and `/meet` already carries what a sequence would need — days until you're in
  the same room and a specific reason to open with — but the campaign and funnel views aren't
  there.
- **Six projects have hand-built dossiers**; the other 656 generate a thinner page from the
  radar data.
- Texas-first on the map. The national data still does work, because FERC's ownership graph
  is what connects a Texas project LLC to a parent whose people speak anywhere.

## What another week buys

1. **Pull interconnection request codes out of PUCT filing text and match TCEQ permits by
   coordinates.** Only six projects currently reach three source systems, because PUCT filings
   often carry no county and TCEQ files under plant names that don't match queue names. These
   two joins are the difference between two sources per project and four or five.
2. **Earnings call transcripts and project-finance news** — the signals that actually mark a
   final investment decision, which we currently infer from ERCOT's financial-security flags.
3. **ERCOT RIOO**, for interconnection requests that never reach the monthly GIS report.
4. **The outreach sequence and funnel** from Track 2's second job, anchored to the conference
   date already on every row.
5. **Move the crawl itself onto the hourly task**, so the corpus refreshes on the schedule the
   rebuild already runs on, and fold the LLM adjudication in behind it.
