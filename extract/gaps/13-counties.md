# Schema gaps — `counties/agenda_item` (source 13)

What a Legistar agenda item carries that `ProjectSignal` v2 cannot hold. Each is a
proposal for v3, ordered by how much downstream value is currently being dropped.

---

## 1. Agenda-item linkage: the matter is the join key, and it has nowhere to go

A Legistar item carries a spine of natural keys — `matter_id`, `matter_file`
(e.g. `26-2452A`), `event_id`, `event_item_id` — and the **matter** is the durable one:
the same matter reappears across meetings as it moves from briefing to committee to
council vote. That trajectory is exactly the early-stage progression the pipeline wants
to watch ("the reinvestment zone was briefed in March, voted in May"), and it is only
recoverable by joining on `matter_id` within a `client`.

`ProjectSignal` offers only `provenance.record_id` (one crawl envelope) and
`project.aliases` (name strings). Smuggling `matter_file` into `aliases` — the trick
prompt 01 uses for `inr` — is wrong here: `26-2452A` is not a project name, and matter
files are only unique within a client, so cross-client collisions would corrupt entity
resolution rather than help it.

**v3 proposal:** a `provenance.source_keys` object — free-form `{key: value}` of the
source's own natural keys (`{"client": "cityofdallas", "matter_id": 25595,
"matter_file": "26-2452A"}`). Downstream dedupe joins on it per-source; `aliases` stays a
namespace of names. This also retroactively cleans up the `inr`-in-aliases convention.

## 2. The deliberation dimension: what the government *did* is the signal, and it is dropped

The stage ladder records how far a *project* has advanced; an agenda item also records
how far a *decision* has advanced, and the schema has no slot for it. Lost today:

- `body_name` — a briefing before a committee is weaker than an item before the
  Commissioners Court itself.
- `matter_status` / `matter_type` — "Draft" vs "Agenda Ready"; a briefing vs a vote.
- `consent` — a consent-agenda item is a rubber stamp (deal already done, strong
  signal); a contested individual item is still in play.
- The disposition, once minutes exist — approved, tabled, denied. "Tax abatement
  *denied*" currently has no honest encoding at all: the project signal is real, but
  `stage.value` cannot say "the county said no" (it is not `cancelled` — the developer
  may proceed without the abatement).

**v3 proposal:** an optional `deliberation` block on `ProjectSignal`:
`{body, item_kind: briefing|hearing|vote|consent, disposition:
proposed|approved|denied|tabled|null}`. Prompts for non-meeting sources simply omit it.

## 3. Signal-vs-project: an agenda item is often about an *instrument*, not a project

A reinvestment zone, an ordinance, or a Chapter 380 agreement is not a project — it is a
container a project may land in, and a zone can host several projects (or none, ever).
The schema forces the instrument into `project.canonical_name` ("Reinvestment Zone
Number 12"), so downstream resolution will happily merge a zone with the project built
inside it, or count a speculative zone as a live project. The same distinction already
strains other sources (a docket is not a project either) but county paper is where it
breaks: row 1 of the ladder is *made of* instruments.

**v3 proposal:** a `signal_subject` enum on `ProjectSignal` —
`project | zone | agreement | ordinance | policy` (default `project`). Resolution can
then treat non-`project` subjects as *evidence attached to* a project rather than as
project identities, and a zone with no project ever attached ages out instead of
polluting the pipeline count.

## 4. `agenda_file_url`: a second document pointer with no slot

Rows carry both the API query the `title` was read from (the envelope `source_url`) and
`agenda_file_url` — the human-readable meeting agenda PDF, which is what an analyst
actually wants to open and which often bundles the backup materials (the draft agreement
itself). Provenance has exactly one `source_url`, so prompt 13 keeps the machine URL and
drops the PDF. The same shape recurs elsewhere (PUCT `documents_url` vs docket page).

**v3 proposal:** `provenance.document_urls: []` — ordered, first element the primary —
alongside the existing `source_url`, which keeps meaning "where the quoted text lives".

---

## Tagged-sample result

Across the whole 266-item corpus the crawler's tagger (`county-energy-v1`) flagged
exactly **one** agenda item — the City of Dallas / DART interlocal agreement on Tax
Increment Reinvestment Zones — and prompt 13 run over it (`results/13b-…`) **rejects**
it: TIF zones for transit-oriented development fail the keep list's "energy, industrial,
or large-load project" test. So the corpus is currently 0-for-266 on signal, and its one
keyword hit is a false positive the trap rule (⚑ "tagged is a hint, not a verdict")
exists to catch.

That 1/266 says more about corpus composition than about the source. The corpus is
dominated by Dallas *committee* traffic — Landmark Commission, Boards of Adjustment,
Plan Commission — which is structurally noise. Harris County, the client where
county-level data-center and energy deals actually surface (per the catalog's own
rationale), exposes only a rolling ~30-day agenda window through the API, so it
contributes few rows per crawl and none happened to carry a deal in this window. The
implication for sampling and for v3: weight future eval samples toward
commissioners-court items (Legistar `PrimaryBody`), and treat the Harris window as a
freshness constraint — the crawler must poll continuously or the deal items age out of
reach before they can ever be tagged.
