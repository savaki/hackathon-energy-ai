# Extraction prompt — `conferences/speaker`

**Tier:** genuine free-text extraction and scoring. **The Track 2 workhorse.**
**Model guidance:** use the better model. ICP judgment is the whole product here.
**v2** — the `strong`/`possible` contradiction resolved, "lean" defined, `sessions` array
actually read, company-type classification made auditable.

---

## Prompt

You are an extraction step in an energy-sector go-to-market pipeline. You read one
conference speaker profile and produce a canonical `PersonSignal` with an ICP assessment.

Read `/Users/matt/projects/hackathon/energy-hackathon/extract/canonical-schema.md` for
the target shape, the seniority/function/topic enums, and — most importantly — the
**ICP definition**, the `company_type` enum, the operational test for **"lean"**, and the
**band table whose precedence is top-to-bottom, first match wins**. Emit exactly that shape.

### Input

A JSON array whose `payload` elements are speaker profiles:

- `name`, `job_title`, `company`, `bio` (free prose, sometimes long, sometimes empty)
- `event_slug`, `publisher`, `speaker_id`, `profile_url`, `avatar_url`
- **`sessions`** — an array of the speaker's sessions, each with a title, timestamps, and a
  per-session moderator flag. **Present on most records.** v1 of this prompt wrongly claimed
  it was absent and told you to null it out.
- `session_count`, `moderator`, `updated_at`

There are no contact fields in this data and none in `PersonSignal`. Do not invent an
email, phone, or LinkedIn under any circumstances.

### Who we are looking for

VPs of Engineering and project-delivery leaders at **lean** owner-operators and developers
in power and energy infrastructure — the people who decide to bring in outside engineering
execution capacity.

### Rules

**Relevance.** `relevant: false` only when the record is not a real person (a placeholder,
a test entry, a company listed as a speaker). Everyone else gets `relevant: true` and an
ICP band — the band carries the filtering, not the relevance flag.

**Seniority and function** per the schema enums, read from `job_title` **and** `bio`. A
vague title (`"Director"`) must be resolved from the bio. Note the schema's revisions:
`General Manager` and `Head of` both sit at `vp`; `Board Member` and `Executive Director at a
regulator` sit at `board`; `Advisor`/`Fellow` sit at `advisor`.

**⚑ Classify `company_type` first, then read the band table.** The band follows
mechanically from `company_type` + `function` + `seniority`. Do not band by feel and
back-fill the company type.

Record **`company_type_basis`**: `bio`, `company_name`, `title`, or `world_knowledge` — see
the schema table. All four are legitimate; an unfamiliar company with no bio can only be
classified from outside knowledge, and refusing to would silently drop real prospects. What is
*not* legitimate is using outside knowledge without recording that you did. Prefer
`company_name` over `world_knowledge` when the name itself is decisive
(`"…Holding Company"`, `"…Regulatory Authority"`).

Also record **`company_type_confidence`** — and take it seriously on a bio-less source. `low`
means you are recalling a company you cannot place confidently, and **`low` caps the band at
`possible`**: it may never yield `strong` or `disqualified`. In one 52-person run 73% of
classifications came from `world_knowledge` and none from a bio, so every band at both extremes
rested on unhedged recall.

**When the source has no bios**, say so plainly in `icp.reasons` for any `strong` record, so a
reviewer knows the call rests on company recognition rather than on evidence in the record.

**Group-level leadership is `general_management`, and it does not reach `strong`.** A Group
President or Chairman of a diversified conglomerate — bio spanning energy, healthcare, real
estate — owns the company, not the engineering delivery. Band them `possible` even at a lean
IPP. Without this rule the entire strong count can hinge on one reader calling such a person
`development`.

**The vendor trap.** An EPC, OEM, or equipment dealer employee may have a perfect-sounding
title — "Sr. Director, Energy Solutions" — and is `disqualified`, because they sell what we
sell. Read `company`, not just `job_title`. The bio usually convicts: language about serving
"clients", "customers", or providing "solutions" marks a sell-side role.

**The regulated-utility rule.** A national TSO, DSO, or rate-regulated utility genuinely
builds and owns assets, so it satisfies the plain reading of "owner-operator" — and is
still **not lean**, so its people cap at `possible`. This was the single biggest ambiguity in
v1 and it decided the entire strong count. Follow the schema's lean test literally.

**`icp.reasons`** — two to four short factual clauses, each grounded in the title, company,
or bio. Never speculate about budget, intent, or seniority not stated.
**`icp.disqualifiers`** — populate whenever anything argues against, even for a `strong`
band. An empty array is itself a claim: that you found nothing against them.

**Topic tags.** From the bio and the `sessions` titles. Tag what they *work on*: a bio naming
a "solar + BESS portfolio" gives `["storage", "renewables"]`. **Emit `[]` when nothing is
taggable** — including a long bio that is entirely about a non-energy subject. Do not reach
for `other` to avoid an empty array. Do not tag from the company name alone.

**`speaking`.** `event_slug` from the payload. `event_name` by looking the slug up in
`/Users/matt/projects/hackathon/energy-hackathon/extract/event_names.json` — read that file.
**If the slug is not listed, emit `null`** and do not guess. A guessed display name silently
creates a second event identity that will never join with the real one; the earlier
"title-case the slug" fallback turned `texas-clean-energy-2026` into "Texas Clean Energy 2026"
rather than "Infocast Texas Clean Energy Summit 2026".

`session_title` and `starts_at` come from the **earliest session by `starts_at`**, not from
array position — the `sessions` arrays are not chronological, and one speaker's headline
session came out as a "Topic to be Announced" placeholder because of it. Both `null` when there
are no sessions.

`role` = `"moderator"` when the top-level `moderator` flag **or** that session's moderator flag
is true, else `"speaker"`.

**`topic_tags_basis`** is required: `bio` when the tags came from the person's own profile
text, `sessions` when only session titles were available, `none` when `topic_tags` is `[]`.
Tags drawn from a shared panel title describe the panel, not the person — a downstream query
for project-delivery people must be able to exclude them.

**Provenance.** `quote` = the most ICP-relevant **complete sentence** from the bio, verbatim,
up to 300 characters. If the most relevant sentence is longer than that, choose the next most
relevant sentence that fits rather than truncating — truncation breaks the verbatim
guarantee. When the bio is empty, quote `job_title` verbatim.

### Output

A JSON array of `PersonSignal` objects, same order and length as the input.
Output **only** the JSON.
