# NOTES — conference sources (`internal/sources/conferences`)

Wave 2d, the Track 2 source: energy-industry conferences, their sessions, and
their speakers with company affiliation.

Nothing outside `internal/sources/conferences/` was modified except the
registration in `internal/sources/all/` and the two source-count assertions in
`cmd/crawlctl` that a new source necessarily changes. `internal/core/core.go`
was not touched and `go mod tidy` was not run.

Everything marked **VERIFIED** was confirmed against the live sites on
**2026-08-06** through `internal/fetch`, so rate limiting and robots were
honoured. **18 content requests total**, plus robots.txt reads. Where live data
contradicts the brief or `docs/SOURCES.md`, **the live data won** and the
discrepancy is recorded below.

## Status

| Gate | Result |
|---|---|
| `go build ./... && go vet ./...` | clean |
| `go test -race -count=1 ./...` | whole repo passing |
| Coverage, this package | **82.6%** |
| `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build ./cmd/lambda-worker` | arm64 ELF, clean |
| `make e2e` | passing |
| `gofmt -l` | clean |
| Network in `go test` | none — `httptest` + `testdata/` only |

```
internal/sources/conferences/
  doc.go            package docs: datasets, personal-data posture, robots matrix
  artifact.go       Source/dataset names, meta+param keys, artifact store/load, provenance
  catalog.go        KnownUnavailable — the investigated dead ends, with dates
  payload.go        EventRecord, SessionRecord, SpeakerRecord, TimeBasis
  topics.go         DeriveTopicSignals + StripHTML — the derived field
  writer.go         datasetWriter — one BatchWriter per dataset, all discriminated
  gastech.go        GastechCrawler + ParseAgenda
  gastech_parse.go  DecodeAgenda, ParseAgendaTime, NormaliseLinkedIn
  clarion.go        ClarionCrawler — sitemap-driven, four job generations
  clarion_parse.go  ParseClarionPage — schema.org Person / EducationEvent
  sitemap.go        ParseSitemap — index and urlset
  dcw.go            DCWCrawler — registered, restricted, refuses everything
  probe/main.go     the throwaway live-verification tool (build-tagged `ignore`)
```

Fixtures are **real captures**, trimmed. The two Clarion speaker-page fixtures
are reconstructed from the verbatim JSON-LD blocks captured on 2026-08-06 with
the biography shortened; the surrounding ~195 KB of markup and scripts is
replaced by a skeleton, and each file says so in an HTML comment.

---

## 1. The finding that changes the plan: the extra speakers endpoint is both blocked and unnecessary

The brief asked whether
`https://tcagenda2023.s.cmshelp.dk/agendaList/GetAllAgendaSpeakersApiDataAll`
still exists and whether `linkedinLink` is populated, with a view to joining it
to the sessions. Two answers, and the second makes the first moot.

```
$ curl https://tcagenda2023.s.cmshelp.dk/robots.txt
User-agent: *
Disallow: /
```

**VERIFIED. Blanket exclusion.** No request was made to that host; the fetch
layer refused it before the request went out, which is the correct outcome and
is what the log shows.

**And it is not needed.** `linkedinLink` is present on the nested `user[]` rows
of the agenda payload we already fetch from an unrestricted host — 215 of 552
speaker rows on gastech-2026. The prior research that pointed at the separate
endpoint was working from a payload that apparently lacked it; today's does not.

So the whole speaker join collapses into the one request that was already being
made. There is no second endpoint, no join key to reconcile, and no compliance
problem.

---

## 2. Gastech family — VERIFIED, and richer than the brief said

```
GET https://conferenceapiagenda.s.cmshelp.dk/AgendaList/GetAllAgendaDataAllGastech?eventName={slug}
```

`conferenceapiagenda.s.cmshelp.dk/robots.txt` returns **HTTP 404** — no rules
served, which RFC 9309 §2.3.1.3 treats as unrestricted. Confirmed with
`Client.CheckRobots`.

### Confirmed exactly as the brief said

| Claim | Result |
|---|---|
| HTTP 200, ~2.2 MB, **top-level JSON ARRAY** for gastech-2026 | ✅ 2,227,605 bytes, array |
| 175 session objects | ✅ exactly 175 |
| Speakers nested under `user[]` | ✅ 552 rows |
| `startDateTime` uses `T`, `endDateTime` uses a space | ✅ **100% of 481 sessions across all five events**, both directions |
| `sessionCategories` is a comma-joined string; `session_categories` is structured | ✅ |
| `email`, `phone`, `mobile`, `city`, `street`, `postCode` always null | ✅ see §2.2 |

### 2.1 Discrepancies vs the brief

| # | Brief says | Live reality |
|---|---|---|
| 2.1.1 | speaker keys are `id, apiId, …, companyLogo` (23 named) | **34 keys.** The extra ones matter: **`linkedinLink`**, `isModerator`, `companyAddress`, `companyCountry`, `orderId`, `role`, `verificationStatus`, `eventName`, `pS_User_CreatedDate`, `pS_User_ModifiedDate`, `slotsId`. |
| 2.1.2 | `linkedinLink` is absent from the session payload and only on the separate endpoint | **Present, 33.1% populated overall** (546 / 1,647 rows). See §1. |
| 2.1.3 | session keys include `pS_CreatedDate`/`pS_ModifiedDate` as usable timestamps | Both are **null on every session observed**. `updatedAt` is the real modification time and is what `ObservedAt` uses. |
| 2.1.4 | `eventName` identifies the event | **`eventName` is null on every session object.** The slug lives on the nested speaker rows (`user[].eventName`). `DecodeAgenda` reads it from there, so a stored artifact re-parses without its job params. |
| 2.1.5 | — | **`id` on a speaker row is per-APPEARANCE, not per-person.** gastech-2026 has 552 distinct `id` values and **506 distinct `apiId`**. Keying on `id` emits 552 speakers each with one session, instead of 506 with the sessions they actually appear in. `apiId` is the identity. |
| 2.1.6 | — | `tags`, `hosted`, `category`, `dayname`, `startStatus`, `heading`, `subHeading`, `startDateFormatted`, `publishedSessionIdReal` are null on every session; `assets`, `slots`, `slotsUser`, `agendaStartTimeLists` are empty arrays. Nothing was built on them. |
| 2.1.7 | — | **No venue, city, country or event date anywhere in the payload.** Event dates are derived from the earliest/latest session and flagged `dates_derived: true`; venue and organiser come from configuration and are empty unless configured. Never guessed from the slug. |
| 2.1.8 | — | **Timestamps carry no timezone and the venue is not in the payload.** See §2.3. |
| 2.1.9 | — | A `linkedinLink` is sometimes scheme-less (`www.linkedin.com/in/beinggrahul`). `NormaliseLinkedIn` fixes it rather than dropping it. |

### 2.2 The null-rate measurement the brief asked for

Measured across **all 1,647 speaker rows** in the five events that resolve, on
2026-08-06. "Filled" means present, non-null and non-empty.

| Field | gastech-2026 (552) | gastech-2025 (681) | egypes-2026 (281) | aixenergy-2026 (91) | adipec-2025 (42) | **All 1,647** |
|---|---|---|---|---|---|---|
| `email` | 0 | 0 | 0 | 0 | 0 | **0 (100% null)** |
| `phone` | 0 | 0 | 0 | 0 | 0 | **0 (100% null)** |
| `mobile` | 0 | 0 | 0 | 0 | 0 | **0 (100% null)** |
| `fax` | 0 | 0 | 0 | 0 | 0 | **0 (100% null)** |
| `poBox` | 0 | 0 | 0 | 0 | 0 | **0 (100% null)** |
| `postCode` | 0 | 0 | 0 | 0 | 0 | **0 (100% null)** |
| `city` | 0 | 0 | 0 | 0 | 0 | **0 (100% null)** |
| `state` | 0 | 0 | 0 | 0 | 0 | **0 (100% null)** |
| `street` | 0 | 0 | 0 | 0 | 0 | **0 (100% null)** |
| `role` | 0 | — | — | — | 0 | **0 (100% null)** |
| `name` / `firstName` / `lastName` | 552 | — | — | — | 42 | 100% |
| `company` | 552 | — | — | — | 42 | 100% |
| `jobTitle` | 552 | — | — | — | 42 | 100% |
| `country` | 552 | — | — | — | 42 | 100% |
| `avatar` | 552 | — | — | — | 42 | 100% |
| `biography` | 509 (92%) | 636 (93%) | 23 (8%) | 85 (93%) | 0 (0%) | **1,253 (76%)** |
| `linkedinLink` | 215 (39%) | 271 (40%) | 21 (7%) | 38 (42%) | 1 (2%) | **546 (33%)** |
| `companyLogo` | 458 (83%) | 528 (78%) | 15 (5%) | 58 (64%) | 0 | — |
| `companyCountry` | 357 (65%) | — | — | — | 1 (2%) | — |

**The brief's claim is confirmed and extended: nine contact fields, not six, are
null in 100% of rows — half again as many rows as the 1,087 prior research
measured.** Consequently **none of them is emitted**. They are not even declared
on the wire struct, so a publisher that starts populating them cannot leak them
into a record without someone editing this package deliberately.

Note the shape of the exceptions: EGYPES and ADIPEC are much sparser than the
Gastech editions on `biography` and `linkedinLink`. A pipeline that assumes
Gastech-level fill will under-serve them.

### 2.3 Times are wall-clock, and the records say so

`startDateTime` is `"2026-09-14T13:00:00"` and `endDateTime` is
`"2026-09-14 13:30:00"`. Neither carries an offset, and the payload contains no
venue and no timezone — so **there is no correct instant to convert these to**.

Storing them as UTC and saying nothing would silently make a 09:00 in Milan
compare equal to 09:00Z. Instead `SessionRecord` carries
`time_basis: "local-wall-clock"` for Gastech and `"utc"` for Clarion (whose
dates do carry a `Z`). One uniform pair of time fields, one field that says how
to read them. Consumers that ignore it get exactly the bug the field prevents,
but they cannot claim they were not told.

### 2.4 Which slugs resolve

All five, **VERIFIED 2026-08-06**:

| Slug | eventId | Sessions | Speaker rows | Note |
|---|---|---|---|---|
| `gastech-2026` | 202 | 175 | 552 | the primary target |
| `gastech-2025` | 123 | 171 | 681 | past edition, still served |
| `egypes-2026` | 141 | 94 | 281 | sparse bios and LinkedIn |
| `aixenergy-2026` | 248 | 34 | 91 | "ENERGY FOR AI" track — directly on-thesis |
| `adipec-2025` | 148 | **7** | 42 | **resolves but is a fragment.** ADIPEC is a far larger event; treat coverage as partial, not as the programme. |

The event list is **`GastechConfig.Events`, configuration, not logic** — the
endpoint is one URL with a slug parameter, so next year's edition is a config
change. `DefaultGastechEvents` carries the verification date per slug, so an
event that returns nothing is diagnosable rather than mysterious.

---

## 3. Clarion sites — VERIFIED, sitemap-driven

robots.txt read for all four on 2026-08-06:

| Host | robots.txt | Verdict |
|---|---|---|
| `www.powergen.com` | `User-agent: * / Allow: /` | ✅ |
| `www.distributech.com` | `Disallow: /themes/`, `Disallow: /sites/` | ✅ speakers and agenda permitted |
| `dtech-events.com` | `Disallow: /themes/`, `Disallow: /sites/` | ✅ |
| `www.infocastinc.com` | `Disallow: /themes/`, `Disallow: /sites/` | ✅ |

**Discrepancy:** the brief says `dtech-events.com` disallows `/themes/` and
`/sites/`. It does — **at the apex**. `www.dtech-events.com` serves an
essentially empty robots.txt and **301s to the apex**, and `internal/fetch`
refuses cross-host redirects by policy, so the configured URL must be the apex.
The same trap runs the other way for POWERGEN: `powergen.com` 301s to
`www.powergen.com`. Both are pinned in `DefaultClarionSites` with a comment.

### 3.1 Discovery

`powergen.com/sitemap.xml` is a `<sitemapindex>` of **29 children**, of which
three patterns (`speaker`, `session`, `agenda`) select the ones worth having:

```
__media/sitemap_speakers.xml                   86 URLs   (18 KB)
__media/sitemap_2026-conference-sessions.xml  156 URLs   (52 KB)
__media/sitemap_2027-event-agenda.xml
```

**VERIFIED.** `www.distributech.com` has the identical layout including
`__media/sitemap_speakers.xml` (39 children). `dtech-events.com` and
`www.infocastinc.com` declare the same sitemap URL in robots.txt and run the
same CMS but were **not fetched** — they carry no `Verified` date in
`DefaultClarionSites`, and that absence is the honest record of what was
checked.

Using the sitemap rather than crawling is the difference between 240 requests
and several thousand, and it hands over the publisher's own `<lastmod>` per URL
— which becomes each record's `ObservedAt`. That is the real prize; the URL list
is the lesser half.

### 3.2 Per-speaker JSON-LD

Confirmed as described, with two corrections:

| # | Brief says | Live reality |
|---|---|---|
| 3.2.1 | session pages are `Event` | **`EducationEvent`.** An exact `"Event"` match finds nothing. `ParseClarionPage` accepts `Event`, `EducationEvent` and `BusinessEvent`. |
| 3.2.2 | `performer` on session pages is always empty | ✅ **Confirmed on all three session pages fetched** — `"performer": []`, an empty array rather than a missing key. The join must run from the speaker side. `SpeakerCount: 0` therefore means "the publisher listed none", which is why the field is emitted explicitly. |
| 3.2.3 | `sameAs` carries a personal LinkedIn on ~38% of speakers | ✅ shape confirmed. One captured value is `https://www.linkedin.com/in/%20aimee-mills-368b3826` — **a literal percent-encoded space, which does not resolve**. `NormaliseLinkedIn` strips it. `sameAs` also legitimately carries non-LinkedIn profiles, so a non-LinkedIn URL yields an empty `LinkedInURL` rather than a mislabelled one. |

Speaker page fields confirmed present: `name`, `jobTitle`, `worksFor.name`,
`image`, `description` (HTML, stripped on the way in), and `sameAs` when the
speaker supplied one.

**No session or speaker page publishes an abstract or a track**, so
`SessionRecord.Abstract` and `.Tracks` are empty for Clarion. `clarionTracks`
reads `keywords` and `about` anyway, so a publisher turning either on is picked
up with no code change.

Speaker identity is the **URL path** (`speakers/aimee-mills`), not the name:
names are not unique and a publisher fixing a typo in one would otherwise mint a
second person.

---

## 4. `conferences.dcw` — implemented, registered, refuses

`schedule.dcwpower.com/robots.txt`, **VERIFIED verbatim 2026-08-06**, names
**eight** AI-crawler tokens individually with `Disallow: /` — the brief's eight
plus `CloudflareBrowserRenderingCrawler` — and sets
`Content-Signal: search=yes,ai-train=no,use=reference`.

| Decision | Rationale |
|---|---|
| It is **registered**, not omitted | A source absent from the registry is indistinguishable from one nobody thought of. Registering it puts the refusal and its reason in `crawlctl sources`. |
| **Every** job kind refuses, including discover and parse | There is no compliant artifact to parse and no compliant URL to enumerate. Refusing only at fetch would let a run report a successful discovery of work that can never be done. |
| The refusal happens **before a request is constructed** | Tested with an HTTP client that fails the test if called at all — asserting only on the error would pass for a crawler that fetched and discarded the response. |
| **There is no override.** `DCWConfig` has no `AllowRobotsDisallowed` | This is the one real departure from how `tceq.nsr` is modelled, and it is deliberate. Every other restriction in this repo is a blanket `User-agent: *` rule that a bulk-data agreement could legitimately lift. This one **names our crawler class**. There is no version of "we decided to override it" that is not simply ignoring what the publisher said. `all.Config.AllowRobotsDisallowed` rejects the name with an error saying so, and a test fails if a field that looks like an override ever appears on the config. |
| The error quotes the robots.txt in full | Someone will want to argue with this; the argument should start from the publisher's own words. |

It offers a public full-schedule CSV export — no login, one request for the
whole programme. That is exactly the artifact this package wants and exactly
what the robots.txt says not to take. Declined.

---

## 5. Known-unavailable, recorded so nobody re-discovers them

`conferences.KnownUnavailable` is a typed, dated list. Current members:

| Source | Blocker | Detail |
|---|---|---|
| CERAWeek | anti-bot | Akamai 403 to automated clients **including on `/robots.txt` itself**, so the publisher's rules cannot even be read. |
| Reuters Events | anti-bot | DataDome challenges every request, including `/robots.txt`. |
| Gastech separate speakers endpoint | robots | `tcagenda2023.s.cmshelp.dk` → `Disallow: /`. Also unnecessary (§1). |

`schedule.dcwpower.com` is deliberately **not** in this list: it has a real
crawler that reports the restriction through the registry.

---

## 6. Emitted record schemas

`Source` is `conferences` for all three crawlers, so keys are
`records/conferences/{event|session|speaker}/dt=…/part-{disc}-NNNN.jsonl.gz`.

| Dataset | Natural key (→ `RecordID`) | `ObservedAt` |
|---|---|---|
| `event` | `publisher, slug` | Gastech: max session `updatedAt`. Clarion: **zero** — a sitemap index publishes no `<lastmod>` on its children and the site publishes no event dates, so there is no source timestamp. Substituting the fetch time would misrepresent a fetch as an observation. |
| `session` | `publisher, event_slug, session_id` | Gastech: `updatedAt` → `pS_ModifiedDate` → `publishedSessionDate` → `createdAt`. Clarion: the sitemap `<lastmod>`. |
| `speaker` | `publisher, event_slug, speaker_id` | the latest `ObservedAt` across the sessions the person appears in. |

`session_id` is `publishedSessionId` (Gastech) or the URL path (Clarion).
`speaker_id` is `apiId` (Gastech) or the URL path (Clarion).

Every record carries `SourceURL`, `ArtifactKey`, `FetchedAt`, `ObservedAt` and
`ContentHash` per the `core.Envelope` contract. `records.Validate` enforces the
provenance fields at construction, so a speaker record that cannot name its
source page cannot be written.

### Derived fields, marked as derived

`SessionRecord.TopicSignals` is the only computed field:

```json
"topic_signals": {"derived": true, "rule_set": "keyword-v1",
                  "matched": ["ai_compute","data_centre"]}
```

Six signals: `data_centre`, `behind_the_meter`, `gas_to_power`,
`interconnection`, `large_load`, `ai_compute`. It is a whole-word,
HTML-stripped keyword match over title + abstract + tracks, and nothing more —
no score, no classification, no confidence. `rule_set` is stamped on every row
so widening the vocabulary is a visible schema event rather than a silent shift
in what the field means.

Two matching details that are not cosmetic. Word boundaries are mandatory: a
substring match on `AI` fires on "chain", "said" and "Bahrain", and on `BTM` on
any typo containing it, which would raise the signal on most of the corpus and
make the field worthless. And the last word takes an optional plural — the
session that motivated the rule is called *"Decarbonising power, LNG & data
centres"*, which a bare `\b` after "centre" refuses.

`EventRecord.DatesDerived` marks the other derivation: Gastech event dates come
from the earliest and latest session, because the API publishes none.

---

## 7. Part-key collisions: this package is exactly the shape of that bug

`NOTES-parse.md` records the silent data-loss bug where two parse jobs sharing a
`(source, dataset, dt=)` partition both emit `part-0000` and the second
overwrites the first. **Every** run here has that shape:

| Fan-out | Writers sharing a partition |
|---|---|
| Gastech: one parse job per event | 5 events × 3 datasets |
| Clarion: one parse job per page | 240+ pages × 2 datasets, per site |
| Clarion: one event record per site | 4 sites |

So the discriminator is not left to call-site discipline. `datasetWriter`
(`writer.go`) is the only thing in this package that constructs a
`records.BatchWriter`; it takes the artifact key, refuses an empty one with
`ErrNoArtifactKey`, and computes `records.DiscriminatorFromKey` once for all
three datasets. `ParseAgenda` refuses an empty `ArtifactKey` before doing any
work.

Two tests assert on the **object store**, never on the returned `core.Result` —
a `Result` reports only its own writer's keys, so both colliding jobs report
success either way:

| Test | Reverting the discriminator produces |
|---|---|
| `TestGastechCrawler_twoEventsInOnePartitionBothSurvive` | 1 part per dataset, want 2; 5 session records survive of 10 |
| `TestClarionCrawler_twoPagesInOnePartitionBothSurvive` | 1 part, want 2; 1 speaker survives of 2 |

Both were **verified by mutation, not by assumption** — reverting only the
discriminator's participation in the key, leaving everything else in place,
produces exactly the failures above. Three further mutations were run against
the other load-bearing findings, and all three are caught:

| Mutation | Test that fails |
|---|---|
| `Discriminator: d.disc` → `""` | both collision tests, plus `sitemapDrivenDiscoveryToRecords` |
| speaker key `apiId` → `id` | `speakerAppearingTwiceIsOneRecordWithTwoSessions` |
| drop the space-separator datetime layout | `theCapturedFixtureUsesBothSeparators` |
| drop the `sameAs` → LinkedIn extraction | `linkedInFromSameAsAndItsAbsence` |
| Clarion performer key `URL` → `name` | `sessionWithPerformersKeysThemTheSameWayTheSpeakerPageDoes` |

`TestGastechCrawler_reparseIsIdempotentAndClockIndependent` pins the other half:
it re-runs the exact parse job the fetch enqueued **after advancing the clock 72
hours** and asserts the key set and the bytes are identical. A discriminator
derived from a counter, a UUID or the clock would give the replay a new key,
orphaning the original part and double-counting every record in it.

---

## 7a. Review findings, and what was done about them

Two independent reviews were run over the finished package — a quality pass on
tests and coverage, and an architecture pass on idioms, performance and
untrusted-input handling. Neither found a Critical or High issue. What they did
find is recorded here rather than quietly fixed, because two of the items are
about a field that is *dormant today*, which is the kind of defect that survives
review by never executing.

**Clarion session `SpeakerIDs` was keyed on the performer's NAME.** The speaker
side is keyed on the page path (`speakers/aimee-mills`) precisely because a name
is not unique. The session side used `performer[].name`, which can never match
it. Dormant, because every observed session page publishes `"performer": []` —
so the day a Clarion site starts listing performers, the field would have filled
with values that look like a working join and are not, with no test able to tell.
Fixed: the identifier now comes from `performer[].url` through the same
`pagePathID` the speaker side uses, and a synthetic non-empty-performer test
cross-checks the two sides produce identical ids from the real speaker fixture.
`SpeakerCount` is now "what the publisher listed" and `SpeakerIDs` "the subset
that can be keyed"; a performer with no URL is counted in
`ClarionPage.UnresolvedPerformers` and logged rather than dropped.

**Clarion had no idempotent-reparse test.** Gastech did. Added — it replays the
exact parse job after advancing the clock 72 hours and asserts byte-identical
parts.

**A dead `sum.badTimes += 0`** left over from a refactor meant a session with no
usable identifier was dropped with only a per-occurrence log and no aggregate
signal. It now increments `skippedUnkeyed`, which is logged *and* carried in
`Result.Notes` alongside the hidden and bad-time counts, so a scheduled run
reports it without anyone grepping logs.

**`GastechEvent.Verified` and `ClarionSite.Verified` were write-only.** They now
do the job their doc comments claim: when an event returns an empty agenda, or a
site's sitemap index selects no child, the warning names whether that source's
layout was ever confirmed live. A verified source returning nothing is a change
at the publisher; an unverified one returning nothing was probably never right.
Different reactions, so the log distinguishes them.

**An unused `itoa` helper** was removed.

---

## 8. Design decisions worth arguing with

- **Three crawlers, not one.** They have three different robots postures, and
  `all.Describe` derives default-enablement from `RobotsRestricted()`. One
  crawler covering all three would have to report `true` and would take Gastech
  and Clarion out of default runs to describe a restriction that applies to
  neither.
- **Clarion's fan-out decisions live in `parse`, not `fetch`.** `fetch` stores
  bytes and enqueues a parse; `parse` emits records *and* returns the next
  generation of fetch jobs. That makes the entire four-generation crawl
  replayable from stored artifacts with no further requests to the publisher,
  which is the property `docs/ARCHITECTURE.md` separates fetch from parse to
  get. It costs one extra job per generation.
- **Contact fields are not declared on the wire struct**, not merely omitted
  from the record. Omitting at the record layer leaves the values sitting in
  memory one field-copy away from being emitted.
- **`checkSameSite` refuses any target whose origin differs from the site's
  own** (host *and* port, with scheme defaults applied). Sitemap contents are
  publisher-controlled but are still input, and a compromised or misconfigured
  sitemap would otherwise point this crawler at an arbitrary host using our
  user-agent and our politeness budget. The sitemaps protocol requires
  same-host anyway, so nothing legitimate is lost.
- **Artifact filenames are derived from URLs and are therefore sanitised**
  (`safeFilename`), because an unescaped `/` or `..` in a sitemap-supplied slug
  would move the artifact out of its prefix — which both object stores reject
  outright, turning a bad sitemap into a hard production failure.
- **A hidden session is not emitted by default.** `hideSession: "True"` (a
  string, not a JSON boolean) means the organiser pulled it from the public
  programme. `GastechConfig.IncludeHidden` exists for whoever decides otherwise.
- **An empty agenda is a no-op, not a failure.** An edition whose programme is
  not yet published legitimately returns `[]`; alarming nightly until the
  programme lands would train everyone to ignore the alarm. A **non-array** body
  is a failure, because that is what an unknown slug and a changed API both look
  like.
- **A Clarion page with no JSON-LD is a no-op; a page with JSON-LD we do not
  recognise is an error.** The sitemaps list section index pages alongside the
  individual ones, so the first is expected. The second means the publisher
  changed their structured data, which is a regression worth seeing before the
  record count quietly drops to zero.

---

## 9. What the operator needs to wire up

1. **Constructors, not `init()`**: `conferences.NewGastech`,
   `conferences.NewClarion`, `conferences.NewDCW`. Already registered in
   `internal/sources/all`.
2. **`conferences.dcw` is excluded from default runs** and, unlike `tceq.nsr`,
   cannot be enabled by any configuration. `--include-restricted
   --source=conferences.dcw` will run it and it will fail loudly, which is the
   correct outcome.
3. **Rate limits.** Suggested `fetch.HostRate`, all burst 1:
   `conferenceapiagenda.s.cmshelp.dk` 0.5 req/s (five requests a run, each
   large); `www.powergen.com`, `www.distributech.com`, `dtech-events.com`,
   `www.infocastinc.com` 0.5 req/s each — a full Clarion sweep is ~240 requests
   per site, so at 0.5 req/s that is eight minutes per site, spread across
   independent jobs.
4. **Schedules.** Gastech weekly — a programme firms up over months, not hours,
   and the conditional request makes an unchanged edition free. Clarion weekly
   for the same reason. Neither is a daily change feed.
5. **Queue placement.** The two live crawlers hit five distinct hosts; if the
   per-domain queue split is followed strictly, Clarion wants its own queue
   because its fan-out is two orders of magnitude larger than Gastech's.
6. **Secrets: none.** No API keys, no logins, no cookies.
7. **`deploy/variables.tf` `discover_jobs`** does not yet list
   `conferences.gastech` or `conferences.clarion`. Adding them is a one-line
   change per source; `conferences.dcw` must **not** be scheduled — a blanket
   refusal on a timer is a permanent alarm, the same reason `tceq.nsr` was
   removed from the schedule.

---

## 10. Concerns for the owner of `internal/core`

Not blocking; `core.go` was not modified.

1. **`Result` still has no field for a partial or refused outcome.** A DCW job
   returns an error, and the runtime cannot distinguish "this will never
   succeed, do not redeliver" from "the host was down". Both dead-letter after
   `MaxAttempts`. `tceq.nsr` has the same property. A `Result.Terminal bool`, or
   a sentinel the runtime recognises, would let a policy refusal stop
   immediately rather than burn four deliveries first.
2. **`Envelope` has no field for "this record describes a natural person".**
   Three of the datasets in this repo now carry personal data and the rest do
   not, and the only thing distinguishing them is the dataset name. If a
   retention or erasure policy is ever needed, it will want a flag on the
   envelope rather than a hard-coded list of dataset names in whatever
   implements it.
3. Echoing `NOTES-parse.md` and `NOTES-tx.md`: this package uses exactly one
   concrete payload type per dataset, per the rule `Envelope.Payload` now
   documents.
