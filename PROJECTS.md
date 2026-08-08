# Demo projects — the joined five (multi-source + a person to meet)

Each of these stitches 2–3 independent source systems into one project AND has a
named conference speaker reachable through the company graph. That's both judging
bonuses in one click: cross-source entity resolution and the projects↔people join.
Contact paths and reasons render live in the Origination panel.

1. Myrtle Solar — COD, 313 MW, Brazoria County (the three-system star)
Four observations, three systems: ERCOT MORA lists units U1 and U2, EIA-860M has the
LLC with real capacity, and a Texas Comptroller Chapter 380 agreement from Sep 2020
shows the tax-incentive paper trail — economic-development filings years before the
queue data. The contact comes through a FERC ownership edge, not name-matching:
Dominion Energy → Myrtle Solar LLC. Matt Gardner, VP of Power Generation System
Operations at Dominion, is speaking at POWERGEN International. Open with this one:
three source systems, an ownership-graph join, and a person to walk up to.

2. Selenite Springs Solar — FID, 250 MW, Pecos County (the early-stage one)
ERCOT MORA and EIA-860M agree on the project; EIA's status maps it to FID — the
earliest-stage project in the joined set, which is exactly the moment the brief says
origination matters. The owner of record is "NextEra Energy Resources - ERCOT"; the
company-alias resolver ties that to NextEra Energy, whose Yves Masset — Director of
Development, i.e. the actual buyer persona — is speaking at POWERGEN International.

3. Yellow Cat Wind — Construction, 270 MW, Navarro County (the perfect title)
EIA-860M (RWE Clean Energy, 270 MW) + ERCOT MORA, resolved across the RWE corporate
family: RWE Supply & Trading and RWE Clean Energy are siblings under RWE AG. The
contact is Jacob Meins, CCO (Origination) at RWE Supply & Trading, speaking at
Gastech 2026 on LNG portfolio strategy — his literal job title is the name of the
product you're demoing. Also the only wind project in the set. (A separate PUCT
interconnection agreement filed by "Yellow Cat Wind, LLC" with Oncor sits one
un-merged cluster away — a nice "what the system would stitch next" aside.)

4. Armadillo Solar Center — Construction, 175 MW, Navarro County (two doors into AES)
EIA-860M (AES Clean Energy) + ERCOT MORA. The alias resolver maps AES Clean Energy
up to AES Corporation, which yields two different contacts at two different events:
Dr. Erin Boyd, Chief Digital Commercial Transformation Officer, at Gastech 2025, and
Scott Chapin, Principal Combustion Turbine Engineer, at POWERGEN. Good beat for "the
graph gives you a choice of door — commercial or technical."

5. Starr Solar Ranch — Construction, 180 MW, Starr County (the breadth story)
ERCOT MORA (units U1/U2) + EIA-860M, owned by Lightsource Renewable Energy Asset
Management — which the resolver identifies as Lightsource bp, bp's solar platform.
That one link lights up fourteen bp speakers across Gastech 2026, EGYPES 2026 and
ADIPEC 2025 — lead with Kathy Wu, SVP Asia Pacific, at Gastech. Close on this one:
a single SPV↔parent resolution turning one Texas solar farm into a global
conference-contact map.

Suggested order is as listed: strongest evidence first (three systems + ownership
edge), then earliest stage, then the three flavors of the company-family join
(sibling brand, two-door, one-to-many). Every claim on screen traces to a filing —
click any timeline event to open the underlying document.

---

# Original five (single-source stage narrative — kept for reference)

1. Mule Deer Solar — FEL-2 (the "we saw it first" opener)
Mule Deer Solar LLC, Deaf Smith County. The only public footprint is a notice of appearance of counsel and direct testimony in an Xcel CCN docket — no interconnection agreement, no permit, nothing a queue-watcher would catch. Stage confidence is deliberately low (0.5), which lets you show off confidence scoring as a feature, not a weakness. This is the thesis of the whole brief: a project surfaced at concept/feasibility from an oblique legal signal, before any RFP exists. Open with it.

2. Misae Solar III — FID
Filed as "Greenalia Solar Power Misae III, LLC" in Childress County. Two stories in one project: entity resolution (the display name and the LLC name only partially overlap, and Greenalia is a real Spanish developer you can name-drop) and stage inference — the system reads an EWG self-certification notice, a wonky FERC-adjacent filing, as evidence the project has hit final investment decision. It's your only FID-stage project, and it shows the system inferring stage from a filing type rather than from an announcement.

3. Aurelius 2 Solar — IA signed (the entity-resolution hard case)
The project is called Aurelius 2, but the SGIA was executed by IP Roman, LLC — zero name overlap. This is exactly the "same project, different names, filed under a holding company" hard case the brief says wins the judging. Click it and the stitched story shows a project name and an unrelated LLC resolved into one entity with 0.88 confidence. (Swap-in alternative at this stage: Star Dairy, where two sibling LLCs — solar and storage — merge into one hybrid project.)

4. Eagle Springs Solar + BESS — Construction (the richest timeline)
Two LLCs (Eagle Springs Solar, LLC and Eagle Springs BESS, LLC) resolved into one Reeves County project, with four filings on a single day (Aug 7 — yesterday, in demo time): Emergency Operations Plans and PGC registrations for both halves. The stage-inference logic is intuitive enough to explain out loud to a judge: "you only file an Emergency Operations Plan when you're about to energize." Most events of any project in the dataset, so the single-screen project story looks fullest here.

5. Gulf Wind — COD (the operating asset with a live plot)
Pattern Gulf Wind LLC, 283 MW in Kenedy County — a real, recognizable developer (Pattern Energy). It's already operating, but it's still generating signal: a joint complaint against ERCOT filed together with Logan's Gap Wind, with ERCOT's response landing Aug 3. That gives you two demo beats: the pipeline doesn't go dark at COD (market disputes are origination-relevant intelligence too), and the joint complaint links two projects in your graph — a small taste of the cross-entity join the bonus track rewards.

Suggested demo order is exactly that sequence — early to late — so the narrative is "watch a project move through the funnel, and notice we saw each one from a different kind of filing": legal counsel appearance → EWG certification → SGIA under a shell LLC → emergency-ops filings → market dispute. Five stages, five different source-signal types, three entity-resolution stories, and every filing is real and less than a week old.
