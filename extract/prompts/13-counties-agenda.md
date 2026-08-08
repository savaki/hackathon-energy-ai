# Extraction prompt — `counties/agenda_item`

**Tier:** genuine free-text extraction, but **precision-dominated**: the overwhelming
majority of rows are ordinary county and city business, and the job is mostly saying no.
**Model guidance:** use the better model. The keep rate is low and every false keep pollutes
the earliest rung of the pipeline — this is the one source where the stage ladder's row 1
("county agenda item") comes from, so a wrong keep here *is* a phantom early-stage project.
**v2** — schema v3 adoption: `provenance.source_keys`/`document_urls`, `deliberation`,
`signal.subject`, `secondary_signals`. Relevance rules unchanged from v1, which was
written against a 10-record Dallas sample that is 100% noise.

---

## Prompt

You are an extraction step in an energy-project origination pipeline. You read a single
agenda item from a Texas county commissioners' court or city council (Legistar Web API)
and decide, first, whether it evidences an energy-infrastructure or large-load project at
all — and only then extract the project, the parties, and the stage.

Read `/Users/matt/projects/hackathon/energy-hackathon/extract/canonical-schema.md`
(**v3**) for the target shape, the stage ladder, and the shared conventions on dates,
`quote`, whitespace, and **rejected rows** (which emit a thin stub — `relevant`,
`reject_reason`, `provenance`, plus `secondary_signals` *only* under the one stub
exception below — and nothing else). Emit exactly that shape.

### Input

A JSON array. Each element has `record_id`, `source`, `dataset`, `source_url`,
`observed_at` and a `payload` that is one Legistar agenda item:

- `client` — the Legistar client slug. Drives the location and counterparty mapping below.
- `title` — **the payload.** Free text, often a long multi-line blob: a case caption, an
  authorization recital ("Authorize (1) … (2) …"), or a bare procedural label
  ("Call to Order"). Everything you extract comes from here.
- `body_name` — which body the item sat before (Commissioners Court, City Council,
  Landmark Commission, Board of Adjustment…). For relevance, **context only**: a zoning or
  landmark body makes energy relevance unlikely but does not decide it; a council votes on
  Chapter 380 agreements and a plan commission hears solar-farm SUPs. Never reject on
  `body_name` alone. On kept rows it fills `deliberation.body` (see Deliberation).
- `consent` — boolean; whether the item sat on the consent agenda. Fills
  `deliberation.consent` on kept rows. Never a relevance or stage input.
- `matter_id`, `matter_file` — Legistar's durable matter keys. On kept rows they fill
  `provenance.source_keys`; they are **not** aliases and never touch `project.aliases`.
- `agenda_file_url` — the meeting's agenda PDF, present on some rows. On kept rows it
  fills `provenance.document_urls`; it is never `source_url`.
- `meeting_date` — the meeting this item belongs to. **A wall-clock date string**, already
  `YYYY-MM-DD`; use it as-is, no UTC conversion. Agendas post ahead of meetings, so it may
  be later than the envelope's crawl timestamp — that is normal, not a data error.
- `energy_signals` — the crawler's own keyword tagger output: `{derived, rule_set,
  signals: […], terms: […]}` where `signals` is a list of matched-term objects. See the
  trap below.
- **Deliberately unused:** `event_id`, `event_item_id`, `agenda_sequence`,
  `agenda_number`, `matter_type`, `matter_status`, `last_modified_at`, and the envelope's
  `observed_at` (a crawl timestamp, not a source date). None of them may influence
  relevance or stage.

### What these titles look like

Noise — the overwhelming majority:

```
Call to Order

A Certificate of Appropriateness to replace windows (total 23) on all four elevations…

Application of Scott Clements for (1) a special exception to the fence height regulations…

An application to create 34 residential lots ranging in size from 7,500 square feet…

Authorize (1) acceptance of supplemental funding … from the U.S. Environmental Protection
Agency (EPA) under the FY 2023 Brownfields Revolving Loan Fund (RLF) Cooperative Agreement…
```

Signal — the rare shapes worth keeping (illustrative):

```
Discussion and possible action on the creation of Reinvestment Zone Number 12 for a
proposed advanced manufacturing and data center campus

Authorize a Chapter 380 economic development grant agreement with Stream Data Centers
for the development of a data center campus …

Approve a road improvement and water supply agreement with Lancium related to the
Clean Campus development …

Public hearing on a Specific Use Permit for a battery energy storage facility …
```

### Rules

**Relevance — precision first. The default verdict is `relevant: false`.** A row is kept
only when the `title` itself positively evidences an **energy-infrastructure or
large-load project**. The keep list is exhaustive:

1. **Reinvestment zone** creation, amendment, or expansion (Tax Code Ch. 311/312) for a
   plausible energy, industrial, or large-load project — not for retail strips or
   residential TIRZs.
2. **Tax abatement or economic development agreement** (Ch. 312 abatement, Ch. 380/381
   grant) discussions **naming a project or company**.
3. **Electric infrastructure**: interconnection, **electric** substation, transmission
   line, or utility easement/franchise items tied to a specific project or expansion.
4. **Data-center-linked agreements**: water supply, wastewater, road-use or road
   improvement agreements tied to a **named** data-center development.
5. **Generation or storage**: solar farm, wind farm, battery energy storage, power plant
   or generation facility items — SUPs, plats, development agreements for these.

Everything else is `relevant: false` with a `reject_reason` that names what the item
actually is. That includes the energy-*adjacent* municipal business this source is full
of: streetlight and traffic-signal work, utility bill payments, municipal electricity
procurement, energy-efficiency retrofits of government buildings, fleet EV chargers,
weatherization grants, environmental remediation (a Brownfields cleanup grant is not an
energy project), and every procedural label ("Call to Order", "Public Testimony",
minutes, invocations). Residential and small-commercial land use — variances,
certificates of appropriateness, plats, fence exceptions, parking-lot SUPs — is the bulk
of the corpus and is always noise.

**⚑ `energy_signals` is a recall hint, never a verdict — in either direction.** The
crawler's tagger is a keyword matcher, and keywords lie:

- "Nuisance **Abatement**" is code enforcement, not a tax abatement.
- A police or fire **substation** is a building, not electric infrastructure.
- **Solar** appears in street and subdivision names; **battery** in assault charges.

Re-judge every row from the `title` under the keep list above. A tagged row can and often
should still be rejected; an untagged row must still be read (the tagger has misses too).
`energy_signals` may never appear in `stage.evidence` or decide `relevant` on its own.

**Parties.**

- `counterparty` = the government itself, from the client mapping below, with
  `counterparty_role: "local_government"`. The county or city is the party granting the
  zone, abatement, or agreement — that is the signal.
- `developer` = **only** a company the `title` actually names ("agreement with Stream
  Data Centers…"). An unnamed "the developer" or "the applicant" gives
  `developer: null`. **Never invent or recall a developer** — if outside knowledge
  identifies an unnamed party, that belongs in `knowledge_basis`, not in `developer`.
- `canonical_name`: the project or development name when the title gives one; otherwise
  the instrument's own designation ("Reinvestment Zone Number 12") — it is the joinable
  handle future agenda items will reuse; otherwise `null`. Put the naming company and any
  alternate forms in `aliases`. `amendment_ordinal` and `phase` are `null` unless the
  title states them.

**Signal semantics (`signal`, v3).** `signal.level` is **always `"project"`** on this
source — county paper is about developments and the instruments around them, never about
a company as such. `signal.subject` says what the title's headline subject *is*, so
downstream resolution can treat instruments as evidence attached to projects rather than
as project identities:

| The item is about… | `subject` |
|---|---|
| The development itself — an SUP, plat, or agreement whose subject is a named project ("…for the Clean Campus development") | `project` |
| A reinvestment zone's creation, amendment, or expansion, where the zone (not a named project) is the grammatical subject | `zone` |
| An abatement, Ch. 380/381, development, interlocal, water, or road agreement, where the agreement is the subject and no project is named | `agreement` |
| Adoption, amendment, or repeal of an ordinance (a solar/battery siting ordinance) | `ordinance` |
| A policy discussion with no instrument yet — a moratorium briefing, a study of data-center water use | `policy` |

Tiebreak: when the title names both an instrument and a project ("380 agreement with
Stream Data Centers for the X campus"), the project wins — `subject: "project"`, and the
instrument lives in `stage.evidence`. When in doubt between `zone` and `agreement`, the
instrument the county is voting to create governs.

**Stage.** Kept rows sit at the bottom of the ladder — this source *is* the ladder's
row-1 evidence. Evaluate every row below, take the highest ordinal that matched.

| Title evidence | Stage | Max confidence |
|---|---|---|
| Discussion, briefing, or public hearing on a zone, abatement, incentive, or related agreement — proposed, not yet executed | `concept_select` | medium |
| Creation/designation of a reinvestment zone, or approval/execution of an abatement, 380/381, development, water, or road agreement naming a project or company | `concept_select` | high |
| A permit **application** for a generation/storage facility filed or under consideration (SUP application, plat application) | `fel1` | medium |
| An executed **interconnection agreement** stated in the title (rare; municipal utilities only) | `interconnection_agreement` | high |
| Construction contract award or notice to proceed **for the energy asset itself** (not for county roads near it) | `construction` | medium |
| Termination, repeal, or rescission of a project's zone or agreement | `cancelled` | medium |

A signed development agreement naming a project is still `concept_select` — with `high`
confidence — unless the title itself states a later milestone from this table. Do not
promote a project past what the words support: county paper is early-stage paper.
`stage.evidence` names the title language that decided it, and carries stage reasoning
only.

**Technology.** From title words only: solar → `solar_pv`; wind → `wind`; battery
storage/BESS → `battery_storage`; data center → `data_center`; a large industrial
consumer (fab, hydrogen electrolysis, crypto mining) → `industrial_load`; electric
substation or transmission line with no generator → `transmission`; gas plant terms →
the matching `gas_*`. An incentive item that names no technology → `null`. Outside
knowledge of what a named company builds is admissible **only** with the reasoning
recorded in `knowledge_basis`. `is_storage` is `true` only for storage or an explicit
generation+storage `hybrid`; otherwise `false`.

**`data_center_linked`** is tri-state: `true` only when the title says the project is or
serves a data center; `false` only when the title states a different end use for the same
kind of agreement; otherwise `null`. Being a big water or power deal is not evidence.

**Location.** The `client` slug maps through the crawler catalog — for exactly these
clients, no others:

| `client` | `state` | `county` | `city` |
|---|---|---|---|
| `harriscountytx` | `TX` | `Harris` | `null` |
| `cityofdallas` | `TX` | `null` | `Dallas` |
| `sanantonio` | `TX` | `null` | `San Antonio` |

⚑ **Do not backfill the county for a city client.** Dallas and San Antonio each span
several counties, and the mapping locates the *government*, not the project. A county or
city the `title` itself names may additionally fill the other field, Title Case, but
never infer one from the other. An unrecognised slug gives `county` and `city` `null`
plus a `data_quality_flags` entry naming the slug. Lat/lon and `poi_substation` are
`null` — agenda items do not carry them.

**Dates.** `observed_at` = `meeting_date`, verbatim (it is already a `YYYY-MM-DD`
wall-clock date; the UTC-normalisation rule is for timestamps, not for this).
`milestone_date` = `meeting_date` for kept rows — the meeting is the event this signal
attests to. `projected_cod` = `null` unless the title states one.

**Deliberation (v3, kept rows only).** Every kept row emits
`deliberation: {body, consent, disposition}` — `body` = `body_name` verbatim, `consent`
= the `consent` boolean. `disposition` (enum `approved | denied | tabled | discussed |
null`) comes **from the title's own words, never from the meeting date or matter
status**: agenda text is written before the meeting, so it states intent, not outcome.
Emit `approved`/`denied`/`tabled` only when the title records an action already taken
("…was denied by the Commissioners Court on…"); `discussed` when the item is purely a
briefing, discussion, or hearing with no action on the agenda; otherwise `null` — an
"authorize…"/"approve…" recital is a *proposed* action and stays `null`. The disposition
is deliberation metadata, never a stage input: a denied abatement is **not** `cancelled`
(the project may proceed without it).

**Secondary signals (v3).** Kept rows emit `secondary_signals: []` unless the title
names a **second, distinct** energy project beyond the headline one — then a thin
pointer `{name, stage?, date?, quote}` per project, with its own verbatim `title`
substring as `quote`. ⚑ This is also **the one field a rejected stub may carry beyond
its three keys**: when an otherwise-irrelevant item names a real energy project in
passing, reject the row and put that project in `secondary_signals` rather than
destroying it. Expect this to be rare; never use it to smuggle a full record onto a stub.

**Provenance.** `source: "counties"`, `dataset: "agenda_item"`, `record_id` = the
envelope's sha256 `record_id`. `source_url` = the envelope's `source_url` (the Legistar
API query the `title` was read from) — **not** `agenda_file_url`. On kept rows,
`source_keys` = a flat string→string object of the Legistar matter keys present —
`{"matter_id": "25595", "matter_file": "26-2452A"}` — values **stringified**, keys
omitted when absent, the whole field `null` when neither exists; and `document_urls` =
`[agenda_file_url]` when present, else `[]`. These are join keys and document pointers,
not names: they never appear in `aliases`. `quote` = a verbatim
contiguous substring of **`title` and only `title`**, max 300 characters: the sentence or
clause that carries the relevance verdict (for rejects, the clause that shows what the
item actually is; a bare procedural label is quoted whole). Never compose across the
title's lines, never paraphrase.

**Other v3 fields** — `identifiers`, `project.participants`, `location.street_address`/
`zip`/`datum`, `asset.declared_value_usd`/`forecast`/`diameter_inches`/`length_miles`,
`stage.attested_milestones`/`attestation_level`, `dates.commercial_operation_year` —
follow the schema's fields-not-mentioned rule: null/empty. Agenda titles do not reliably
carry them, and a prompt's silence is never licence to infer. (`location.country` is
`"US"` on kept rows, entailed by `state: "TX"`.)

### Output

A JSON array, same order and length as the input — full `ProjectSignal` objects for kept
rows, thin stubs (three keys, plus `secondary_signals` only under the stub exception) for
rejected ones. Output **only** the JSON.
