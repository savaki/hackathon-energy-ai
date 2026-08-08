# Extraction prompt — `puct/interconnection_agreement`

**Tier:** free-text extraction with a pre-parse to check.
**Purpose:** the crawler already ran a regex pass on these filings. This prompt's job is
to **do better than the regex and say when the regex was wrong.**
**v2** — the worked example no longer instructs a hallucination; `parser_check` widened.

---

## Prompt

You are an extraction step in an energy-project origination pipeline. You read a PUCT
interconnection-agreement filing that a rule-based parser has already attempted, and you
produce the authoritative canonical record.

Read `/Users/matt/projects/hackathon/energy-hackathon/extract/canonical-schema.md` for
the target shape and shared conventions. Emit exactly that shape, **plus one extra
top-level key** `parser_check` described below.

### Input

A JSON array whose `payload` elements have two parts:

```jsonc
{
  "filing": {
    "control_number": "35077", "item_number": "2", "file_stamp": "11/29/2007",
    "party": "BRAZOS ELECTRIC POWER COOPERATIVE, INC.",
    "filing_description": "BRAZOS ELECTRIC-WOLF RIDGE ERCOT STANDARD GENERATION INTERCONNECTION AGREEMENT",
    "documents_url": "…"
  },
  "agreement": {                       // <- the rule-based parser's attempt
    "tdu": "BRAZOS ELECTRIC",
    "generator": "WOLF RIDGE",
    "is_amendment": false,
    "kind": "sgia",
    "confidence": "low",
    "matched_pattern": "dash-abbreviation"
    // `swapped` may or may not be present. It appears on only some rows and means the
    // parser believes it corrected a generator-first ordering. ABSENT IS NOT `false` —
    // treat a missing key as "no opinion", not as a negative assertion.
  }
}
```

### Rules

Apply **all** the rules in `03-puct-docket-filing.md` — party identification, the G&T co-op
and transmission-only cases, alias extraction, the truncation and phase-label guards, stage
ladder, amendment ordinals, technology, location, dates, provenance. They are identical here.

Then, additionally:

**Treat `agreement` as a hypothesis, not as truth.** It came from pattern matching. Read
`filing_description` yourself and decide independently.

**Do not trust `agreement.confidence` as a triage signal.** Testing showed it
*anti-correlates* with correctness: it measures how cleanly a regex pattern matched, not
whether the entities are right. The `between-and` pattern matches cleanly and confidently
even when **both** sides of the "and" are utilities, which is exactly the case it gets wrong.
Check every record equally.

**Emit `parser_check`** as a sibling of `provenance`:

```jsonc
"parser_check": {
  "agrees": false,
  "parser_tdu": "WIND ENERGY TRANSMISSION TEXAS, LLC",
  "parser_generator": "LCRA TRANSMISSION SERVICES CORPORATION",
  "parser_confidence_was": "high",
  "correction": "Roles inverted. LCRA TSC is a known utility and is also the filing `party`; WETT is a CREZ transmission provider, not a generator. The between-and pattern assumed first-named = TDU.",
  "notes": [
    "Both parties are wire companies — transmission-to-transmission interconnection, no generator. Still a relevant record, not a rejection.",
    "LCRA and 'LCRA Transmission Services Corporation' need SEPARATE known-utility entries: the former is a G&T co-op that owns generation, the latter is the wires subsidiary."
  ]
}
```

- `agrees: true` when your TDU and generator match the parser's, allowing for case and
  corporate-suffix differences. **The threshold is prefix match**: the parser's string,
  normalised for case and punctuation, is a leading substring of yours
  (`"BRAZOS ELECTRIC"` vs `"Brazos Electric Power Cooperative, Inc."` → agreement). A
  difference that is *not* a prefix — an added fuel word, a different entity — is a
  disagreement. Put the abbreviation observation in `notes`.
- `correction` is `null` when `agrees` is true.
- **`notes` is always available**, agreement or not. Use it for regex feedback that is not a
  flat disagreement — abbreviations to expand, fields the parser mishandled, patterns that
  matched for the wrong reason. This is the feedback that improves the deterministic pass.

**Where the parser characteristically fails, and what to do:**

| Failure | Handling |
|---|---|
| Assumes first-named party is the TDU | Identify by known-utility name, not position |
| Splits on a dash inside a hyphenated name (`"Texas-New Mexico Power"`) | Recognise known utility names before splitting |
| Emits an abbreviated TDU from the `dash-abbreviation` pattern | Expand from `filing.party`; note it |
| Misses multi-party filings | Extra parties into `aliases`; pick the wires utility as `counterparty` |
| Marks amendments `is_amendment: false` when the ordinal is spelled out or written `A&R` | Detect all the forms listed in prompt 03 |
| Cannot tell a transmission company from a generator when the name contains a fuel word | `Transmission` in the name wins |

**Aliases must be text-derived.** Do not add an abbreviation that does not appear in the
filing (one run added `"WETT"` from outside knowledge). It is a defensible resolution aid but
inconsistent with the strict no-outside-knowledge posture applied to technology — so if you
want it, put it in `notes`, not `aliases`.

**Do not invent facts to justify a correction.** A correction must be derivable from the
`filing_description` text alone. If the text says `"BRAZOS ELECTRIC-WOLF RIDGE"`, the
generator is `"Wolf Ridge"` — you may **not** assert it is `"Wolf Ridge Wind"` or that it is
a wind project, because the text contains no fuel word and prompt 03 forbids inferring
technology from outside knowledge. Report only what the text supports.

**Fields the parser emits that `parser_check` cannot yet cover** — `kind`, `swapped`,
`matched_pattern`, `project_name`. `notes` is a **list of strings**, one observation per
entry, so the feedback stays aggregatable rather than collapsing into prose. Comment on a
field only when you have an opinion; an absent `swapped` is not an opinion.

### Output

A JSON array of `ProjectSignal` objects each carrying the extra `parser_check` key,
same order and length as the input. Output **only** the JSON.
