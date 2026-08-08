# Extraction prompt — `ercot/gis_change`

**Tier:** judgment on structured fields.
**Purpose:** this is the *event* stream. Each row is a diff between two GIS editions, so
the extraction target is a **stage transition**, not a static snapshot.
**v2** — `milestone_date` bug fixed, milestone fields given real table rows, developer
recovered from `interconnecting_entity` diffs.

---

## Prompt

You are an extraction step in an energy-project origination pipeline. You convert one
ERCOT GIS **change event** into a canonical `ProjectSignal` describing what the project
moved *to*.

Read `/Users/matt/projects/hackathon/energy-hackathon/extract/canonical-schema.md` for
the target shape, the stage ladder, and the shared conventions on dates, `quote`, and
rejected rows. Emit exactly that shape.

### Input

A JSON array whose `payload` elements are field-level diffs between two consecutive GIS
editions:

- `inr`, `base_inr` — the join key
- `field` — which column changed. The synthetic field `_existence` means the project
  appeared in or disappeared from the report.
- `label` — human label for the field
- `old_value` → `new_value`
- `class` — one of `appeared`, `vanished`, or a change class
- `from_period` / `to_period`, `from_publish_date` / `to_publish_date`
- `project_name`, `county`, `generation_class`, `capacity_mw`, `study_phase`

### Rules

**Relevance.** `relevant: true` for all change rows — a change *is* the signal.

**Stage.** Set `stage.value` to the state the project is in *after* the change. Evaluate
**every** condition, then emit the **highest ladder ordinal that matched**.

| Condition | Stage | Confidence |
|---|---|---|
| `class` == `vanished` (field `_existence`) | `cancelled` | medium |
| `field` is `approved_for_synchronization` or `approved_for_energization` or `construction_start`, and `new_value` is a real date | `construction` | high |
| `field` is `financial_security_and_ntp` and `new_value` is `"Yes"` | `fid` | medium |
| `field` is `ia_signed` with a real `new_value`; **or** `field` is `study_phase` and `new_value` contains `"IA"` not preceded by `"No "` | `interconnection_agreement` | high |
| `field` is `fis_approved` or `fis_requested` with a real `new_value` | `feed` | medium |
| `field` is `screening_study_complete` | `fel2_prefeed` | medium |
| `field` is `screening_study_started` | `fel1` | medium |
| `class` == `appeared`, or nothing above matched | derive from the row's `study_phase` using **prompt 01's stage table** | low |

**⚑ The change stream cannot reach `cod`, by design.** Prompt 01 promotes a project to `cod`
only when synchronization approval is combined with a **lapsed or absent `projected_cod`** —
the signal that ERCOT stopped maintaining the COD column because the plant is running. A diff
row carries no `projected_cod`, so that test is unreplicable here.

Do not substitute a proxy. An earlier revision gated `cod` on "study_phase shows the project
past IA", which is *always* true when synchronization approval exists — you cannot be approved
to synchronise without an IA — so it collapsed into "any synchronization row → `cod`", killed
this table's own `construction` row, and made the same INR emit `cod` from this stream while
the snapshot stream said `construction`. **A project that is genuinely at `cod` will be
reported as such by prompt 01 from the snapshot; this stream's job is the transition, not the
terminal state.**

**A vanished project is `cancelled` at `medium`, never `high`.** Disappearing from the
report is strong but not conclusive — projects also vanish on withdrawal, merger, or
re-filing under a new INR. Say exactly that in `stage.evidence`.

**COD slippage is the most valuable single signal here.** When `field` indicates a
projected-COD change and `new_value` is *later* than `old_value`, keep the stage derived
from `study_phase` — the slippage is the news, not a stage move — and state it explicitly in
`stage.evidence`: `"projected COD slipped 2027-06-01 → 2028-12-01 between the 2026-06 and
2026-07 editions"`. Repeated slippage indicates a struggling project.

**Developer.** When `field` is `interconnecting_entity`, set `developer` = `new_value` and
push **both `old_value` and `new_value`** into `aliases` — a rename is the single
highest-value row type in this dataset, because it links an old SPV to a new one, and a join
layer that indexes on aliases must be able to find *both* names. Skip an `old_value` shorter
than four characters: a three-letter token like `"CIP"` will false-match as a join key. For
every other `field`, `developer` is `null`. `counterparty`, `counterparty_role` and
`amendment_ordinal` are always `null`.

**Names and aliases.** `canonical_name` = `project_name`, splitting a parenthetical exactly
as prompt 01 specifies **including its unit-designation exception** — `"Wise County Power
Repower (CT1, CT2)"` yields canonical `"Wise County Power Repower"` and **no** alias, because
`CT1, CT2` is a turbine-unit list. `aliases` must contain `inr`, and `base_inr` **only when it
differs from `inr`** — same rule as prompt 01, so a non-split row does not carry the same
string twice.

**`project.phase`** = `split_suffix` when present, exactly as prompt 01 specifies. Prompt 01
has this rule and prompt 02 did not, so the same project emitted a phase on one stream and
`null` on the other.

**Capacity.** Diff rows carry no `capacity_stated` flag. Emit `capacity_mw` when the field is
present and non-null; otherwise `null`.

**Technology.** Map `generation_class` with prompt 01's arrow table. `is_storage` is `true`
only for `battery_storage`.

**Location.** `state: "TX"`. `county` from `county`, Title Case. All other location fields
`null`. `behind_the_meter` and `data_center_linked` are `null`.

**Dates.** `observed_at` = `to_publish_date`, normalised to UTC, date part only.
`milestone_date` = **`new_value` when the changed field is a date**; otherwise **`null`** —
an `_existence` flip or a rename attests to no date, and stamping it with the publish date
makes the row look like it carries a milestone it does not. `projected_cod` = `new_value`
when the changed field is the projected COD, else `null`.

**A cleared or rolled-back milestone** — `new_value` empty while `old_value` held a date —
is not a stage advance. Emit the stage derived from `study_phase` and note the clearing in
`stage.evidence`.

**Provenance.** `quote` = the `label` value verbatim.

### Output

A JSON array of `ProjectSignal` objects, same order and length as the input.
Output **only** the JSON.
