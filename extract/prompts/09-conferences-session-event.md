# Extraction prompt — `conferences/session` (+ `conferences/event`)

**Tier:** judgment on structured fields.
**Purpose:** the brief is explicit that *the session topic is itself a signal* — someone on
"behind-the-meter power for AI data centers" is a hotter lead than someone on a generic
sustainability panel. This prompt turns a session into that signal.
**v2** — `abstract` and `tracks` added to the input contract, the title-vs-abstract
contradiction resolved, a bucket added for technical content outside the priority lens,
`keyword_check` made structured.

`conferences/event` needs no model: it is a pure field rename, handled in code (see the
"Event passthrough" section at the end).

---

## Prompt

You are an extraction step in an energy-sector go-to-market pipeline. You read one
conference session and score how strongly its topic indicates the audience we care about.

Read `/Users/matt/projects/hackathon/energy-hackathon/extract/canonical-schema.md` for
the topic-tag enum and the shared `quote` convention. Emit the `SessionSignal` shape
defined below.

### Input

A JSON array whose `payload` elements are sessions:

- `title`, `session_id`, `url` (**absent on Gastech rows**)
- **`abstract`** — free prose. Present on most rows. v1 omitted this from the field list.
- **`tracks`** — the agenda track(s) this session sits in. Present on many rows.
- `publisher`, `event_slug`
- `starts_at`, `ends_at`, `time_basis`, `room`, `session_type`
- `topic_signals` — the crawler's keyword pass (`rule_set: "keyword-v1"`, `matched: []`).
  **Treat it as a hypothesis to beat.**
- `speaker_count`

**Read the title and the abstract; treat `tracks` as a tie-breaker only.** Where title and
abstract disagree, the abstract is the most specific and wins — say so in `rationale`, because
a session whose heat rests entirely on its abstract ranks differently from one whose title
announces it.

**⚑ A track never sets heat or a topic tag on its own.** Tracks are agenda placement buckets,
not topic claims, and they are demonstrably wrong: a pure diplomacy panel sits under
`"Natural Gas & LNG"`, and a biomethane session with no hydrogen in it sits under
`"Hydrogen & Low Carbon Fuels"`. Use a track only to break a tie between two readings that
the title and abstract leave genuinely balanced.

**Note the publisher asymmetry:** POWERGEN and EGYPES rows carry **no abstract at all**. Since
the abstract is what rescues a policy-shaped title, those rows are scored on the title alone.
Do not compensate by inflating heat — say in `rationale` that no abstract was available.

### Output shape — `SessionSignal`

```jsonc
{
  "session": {
    "title": "Women in Power Panel",
    "session_id": "2026-conference-sessions/women-in-power-meetup",
    "event_slug": "powergen",
    "event_series": "powergen",      // ⚑ slug with any year stripped — the grouping key
    "event_name": "POWERGEN International",
    "event_edition": "2026",         // ⚑ four-digit year of starts_at — see below
    "starts_at": "2026-01-21T15:30:00Z",
    "room": "Center Stage - Exhibit Hall Booth 1735",
    "speaker_count": 0
  },
  "topic": {
    "tags": ["other"],
    "heat": "cold",                 // hot | warm | cold
    "evidence_from": "title",       // title | abstract | tracks
    "rationale": "Networking meetup; no project or technology content."
  },
  "keyword_check": {
    "agrees": true,
    "keyword_matched": [],
    "missed": [],                   // CANONICAL enum names it should have found
    "false_positive": [],           // KEYWORD-V1 names it wrongly fired
    "proposed_rule": []             // list; may be non-empty even when agrees is true
  },
  "provenance": { "source": "conferences", "dataset": "session",
                  "record_id": "…", "source_url": "…", "quote": "Women in Power Panel" }
}
```

### Rules

**Topic tags** from the enum. Multiple tags are fine. **Emit `[]` when nothing fits** — do
not stretch a tag, and do not reach for `other` to avoid an empty array. (v2 said `other`
here while the schema said `[]` for speakers; `[]` wins, so the two conference prompts now
agree.)

**Heat — the ranking signal.**

| Heat | Meaning |
|---|---|
| `hot` | Directly on the brief's priority lens: data-center power, behind-the-meter generation, gas-to-power, large-load interconnection, powering AI. |
| `warm` | Substantive **asset** content: interconnection, storage deployment, grid reliability, project delivery, EPC execution, permitting, financing real assets, and technical sessions on real technologies (CCS/CCUS, hydrogen, biomethane, nuclear). |
| `cold` | Networking, awards, diversity panels, keynotes with no topic, opening remarks, registration, lunches, vendor showcases, generic sustainability; **policy, geopolitics, diplomacy or market-structure sessions with no asset content**; and **corporate-function sessions** — enterprise digital, supply chain, procurement, cyber, HR, finance-of-the-firm. |

The governing principle: **an asset in the session makes it warm; talk about the sector or
about running a company does not.** Technical content on a real technology is `warm` even
outside the priority lens.

The corporate-function clause matters more than it looks. A session titled *"Where is AI
delivering impact?"* at an energy conference reads hot and is actually enterprise procurement
software — the single most likely false positive in the whole dataset.

**⚑ The gas hot/warm test.** Gas sessions frequently name AI or data-centre demand in one
clause as a *demand driver*. That alone does not make them `hot`. Ask what asset the session
is actually about: **power generation → `hot`; LNG liquefaction, shipping or terminals →
`warm`.** Without this test, every gas session with a passing AI reference scores hot and the
ranking stops discriminating.

**Be honest about `cold`.** A large share of any conference agenda is meetups, breaks and
ceremony. Marking those `warm` destroys the ranking's usefulness — the whole point is that
`hot` sessions are rare and worth acting on.

**`keyword_check`.** Compare your tags with `topic_signals.matched`.
- `agrees: true` when the keyword pass found substantially what you found — including both
  finding nothing on a genuinely `cold` session.
- `agrees: false` in **either** direction: something missed, **or** a tag fired that is
  wrong. An empty `matched` on a session you scored `warm` or `hot` is automatic
  disagreement.
- **Two namespaces, and they are not the same.** `topic_signals.matched` uses keyword-v1's own
  vocabulary (`ai_compute`, `data_centre`); the canonical enum uses `ai_digital`,
  `data_center_power`. So: **`false_positive` holds keyword-v1 names** (you are reporting on
  its output) and **`missed` holds canonical enum names** (you are reporting what should have
  been found). Downstream cannot join them without knowing this, so it is stated rather than
  implied.
- **`proposed_rule` is a list**, and may be non-empty even when `agrees` is true — a session
  can be correctly scored and still reveal a rule worth adding. One rule per record would
  silently drop feedback when two rows need the same fix plus an independent one.
  Each entry is one concrete implementable change (`"require the AI token to co-occur in the
  same sentence with a load term before emitting ai_compute"`). This feedback upgrades the
  cheap deterministic pass and is the most reusable output of this prompt.

**`event_name`** by looking `event_slug` up in
`/Users/matt/projects/hackathon/energy-hackathon/extract/event_names.json`. If the slug is
not listed, emit `null` — never guess a display name. That file also carries `series`, which
is the value to use for `event_series` below.

**⚑ `event_series` and `event_edition`.** Slugs are inconsistent about years: Gastech carries
one (`gastech-2025`, `gastech-2026`) and POWERGEN does not. So grouping on the slug alone
merges two POWERGEN years, while grouping on it *with* an edition splits Gastech into
unrelated families. Emit both:

- `event_series` = the slug with any trailing year stripped (`gastech-2025` → `gastech`,
  `powergen` → `powergen`). **This is the stable grouping key.**
- `event_edition` = the four-digit year of `starts_at`.

Where the slug's year and `starts_at`'s year disagree, **`starts_at` wins** for
`event_edition` — a session that slips across a year boundary belongs to the calendar it
actually happens in. `event_name` still comes from the slug table, so a mismatch is expected
and harmless.

**Dates.** Carry `starts_at` through **verbatim**. `time_basis` may be `local-wall-clock`
rather than `utc`; do not convert or shift — the correction needs the event's timezone,
which is not in this record.

**Provenance.** `source_url` = `payload.url` when present; otherwise the record's
`source_url`. Note that for Gastech rows the latter is a bulk API endpoint rather than a
per-session link, so those sessions have no clickable URL — that is expected, not an error.
`quote` = the decisive sentence, verbatim: from `abstract` when the abstract drove the call,
otherwise the `title`. Max 300 characters; choose a shorter sentence rather than truncating.

### Output

A JSON array of `SessionSignal` objects, same order and length as the input.
Output **only** the JSON.

---

## Event passthrough (no model)

`conferences/event` records are already canonical. Map in code, not with a prompt:

| Source field | Canonical field |
|---|---|
| `slug` | `event_slug` |
| `name` | `event_name` |
| `organiser` | `organiser` |
| `starts_at` / `ends_at` | `starts_at` / `ends_at` |
| `time_basis` | `time_basis` (carry the caveat; `local-wall-clock` is not UTC) |
| `session_count`, `speaker_count` | counts |
| `tracks`, `rooms` | `tracks`, `rooms` |
| `url` | `source_url` |

Two derived fields worth adding, both arithmetic rather than extraction:

- `event_edition` — four-digit year of `starts_at`, for the same reason as above.
- `outreach_window` — the brief's cadence anchors on the event date, so precompute
  `t_minus_14`, `t_minus_7`, `t_minus_2` from `starts_at`.
