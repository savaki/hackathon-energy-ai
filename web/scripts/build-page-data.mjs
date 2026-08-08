// Assembles web/public/page-data.json in the exact shape of the
// designs/map-design/page-query.graphql response (includeProjects=true).
//
// The project list below is hand-curated from real PUCT Interchange daily
// filings fetched 2026-08-02..2026-08-08 (see lambda/cmd/fetch-local). Every
// event links to the actual filing. Locations marked approx=true are inferred
// from the interconnecting utility's territory or the project name, not from a
// filing, and carry reduced confidence. This script is a stopgap until the
// Go/DynamoDB page-data builder replaces it.
import { writeFileSync } from 'node:fs';
import { resolve, dirname } from 'node:path';
import { fileURLToPath } from 'node:url';

const GENERATED_AT = '2026-08-08T21:00:00Z';
const FRESHNESS_DAYS = 14;

const STAGES = [
  { id: 'concept', label: 'Concept', shortLabel: 'Concept', color: '#d4a057' },
  { id: 'fel-1', label: 'FEL-1', shortLabel: 'FEL-1', color: '#cc9a5f' },
  { id: 'fel-2', label: 'FEL-2 / pre-FEED', shortLabel: 'FEL-2', color: '#c4916a' },
  { id: 'feed', label: 'FEED', shortLabel: 'FEED', color: '#a87a58' },
  { id: 'ia-signed', label: 'IA signed', shortLabel: 'IA', color: '#5289a0' },
  { id: 'fid', label: 'FID', shortLabel: 'FID', color: '#47789f' },
  { id: 'construction', label: 'Construction', shortLabel: 'Constr', color: '#4a9c6e' },
  { id: 'cod', label: 'COD', shortLabel: 'COD', color: '#35835a' },
].map((s, order) => ({ ...s, order }));

const SOURCES = [
  { id: 'ERCOT', label: 'ERCOT', color: '#5289a0', homepageUrl: 'https://www.ercot.com' },
  { id: 'PUCT', label: 'PUCT', color: '#a87a58', homepageUrl: 'https://interchange.puc.texas.gov' },
  { id: 'TCEQ', label: 'TCEQ', color: '#4a9c6e', homepageUrl: 'https://www.tceq.texas.gov' },
  { id: 'FERC', label: 'FERC', color: '#7c6b9a', homepageUrl: 'https://elibrary.ferc.gov' },
  { id: 'COUNTY', label: 'COUNTY', color: '#c4916a' },
  { id: 'PRESS', label: 'PRESS', color: '#c45a4a' },
  { id: 'EARNINGS', label: 'EARNINGS', color: '#d4a057' },
];

const PROJECT_TYPES = [
  { id: 'gas', label: 'Gas-to-power' },
  { id: 'btm', label: 'BTM data center' },
  { id: 'battery', label: 'Storage' },
  { id: 'solar', label: 'Solar + storage' },
  { id: 'wind', label: 'Wind' },
];

const LENSES = [
  { id: 'all', label: 'All', projectTypeIds: [] },
  { id: 'gas-to-power', label: 'Gas-to-power', projectTypeIds: ['gas'] },
  { id: 'data-center', label: 'Data center', projectTypeIds: ['btm'] },
  { id: 'storage', label: 'Storage', projectTypeIds: ['battery'] },
  { id: 'renewables', label: 'Renewables', projectTypeIds: ['solar', 'wind'] },
];

const puctDoc = (control, item) =>
  `https://interchange.puc.texas.gov/search/documents/?controlNumber=${control}&itemNumber=${item}`;

const puctEvent = (date, control, item, title, summary, confidence) => ({
  id: `puct-${control}-${item}`,
  occurredOn: date,
  sourceId: 'PUCT',
  title,
  summary,
  confidence,
  reference: {
    label: `PUCT Interchange · ${control}-${item}`,
    url: puctDoc(control, item),
    documentId: `${control}-${item}`,
  },
});

// approx=true locations are territory/name inferences, not filing facts.
const PROJECTS = [
  {
    id: 'star-dairy',
    name: 'Star Dairy Solar + Storage',
    aliases: ['Star Dairy Solar, LLC', 'Star Dairy Storage, LLC'],
    type: 'solar', mw: 0, stage: 'ia-signed', conf: 0.9,
    loc: { county: 'Lamb', zip: '79339', lng: -102.35, lat: 34.06, approx: true },
    events: [
      puctEvent('2026-08-04', 35077, 2543, 'SGIA executed (solar)', 'Standard Generation Interconnection Agreement between Oncor and Star Dairy Solar, LLC filed in the ERCOT SGIA docket.', 0.92),
      puctEvent('2026-08-04', 35077, 2544, 'SGIA executed (storage)', 'Companion SGIA between Oncor and Star Dairy Storage, LLC — co-located storage under a separate LLC, same site.', 0.92),
    ],
  },
  {
    id: 'aurelius-2',
    name: 'Aurelius 2 Solar',
    aliases: ['IP Roman, LLC'],
    type: 'solar', mw: 0, stage: 'ia-signed', conf: 0.88,
    loc: { county: 'Limestone', zip: '76642', lng: -96.58, lat: 31.55, approx: true },
    events: [
      puctEvent('2026-08-04', 35077, 2541, 'SGIA executed', 'SGIA between Oncor and IP Roman, LLC — the filing itself names the project Aurelius 2 Solar. Entity resolved: IP Roman, LLC ↔ Aurelius 2 Solar.', 0.9),
    ],
  },
  {
    id: 'embergreen',
    name: 'EmberGreen Energy Center',
    aliases: ['EmberGreen Energy Center LLC'],
    type: 'battery', mw: 0, stage: 'ia-signed', conf: 0.75,
    loc: { county: 'Harris', zip: '77002', lng: -95.4, lat: 29.79, approx: true },
    events: [
      puctEvent('2026-08-04', 35077, 2542, 'SGIA executed', 'SGIA between CenterPoint Energy Houston Electric and EmberGreen Energy Center LLC. Technology not stated in the filing; typed storage pending confirmation.', 0.85),
    ],
  },
  {
    id: 'southern-select',
    name: 'Southern Select Energy Storage',
    aliases: ['Southern Select Energy Storage LLC'],
    type: 'battery', mw: 0, stage: 'ia-signed', conf: 0.85,
    loc: { county: 'Galveston', zip: '77590', lng: -94.94, lat: 29.39, approx: true },
    events: [
      puctEvent('2026-08-03', 35077, 2540, 'SGIA Amendment No. 1', 'Amendment No. 1 to the ERCOT Standard Generation Interconnection Agreement with Texas-New Mexico Power — an executed IA being actively amended.', 0.88),
    ],
  },
  {
    id: 'bobcat-bluff-storage',
    name: 'Bobcat Bluff Storage',
    aliases: ['Cub Storage, LLC', 'Bobcat Bluff Storage SLF'],
    type: 'battery', mw: 0, stage: 'ia-signed', conf: 0.85,
    loc: { county: 'Archer', zip: '76351', lng: -98.62, lat: 33.6, approx: true },
    events: [
      puctEvent('2026-08-06', 35077, 2545, 'SGIA Amendment No. 1', 'Amendment No. 1 to the Oncor SGIA for Cub Storage, LLC — filing names the project Bobcat Bluff Storage SLF, suggesting storage co-located at the Bobcat Bluff wind site.', 0.88),
    ],
  },
  {
    id: 'greyhound-solar',
    name: 'Greyhound Solar',
    aliases: ['Rockhound Solar 2, LLC'],
    type: 'solar', mw: 0, stage: 'ia-signed', conf: 0.85,
    loc: { county: 'Midland', zip: '79701', lng: -102.03, lat: 31.87, approx: true },
    events: [
      puctEvent('2026-08-06', 35077, 2546, 'SGIA Amendment No. 3', 'Third amendment to the Oncor SGIA for Rockhound Solar 2, LLC (project name: Greyhound Solar). Repeated amendments signal an active path to construction.', 0.88),
    ],
  },
  {
    id: 'comanche-bess',
    name: 'Comanche BESS',
    aliases: ['Energos BESS, LLC'],
    type: 'battery', mw: 0, stage: 'ia-signed', conf: 0.85,
    loc: { county: 'Comanche', zip: '76442', lng: -98.6, lat: 31.9, approx: true },
    events: [
      puctEvent('2026-08-06', 35077, 2547, 'SGIA executed', 'SGIA between Oncor and Energos BESS, LLC — filing names the project Comanche BESS.', 0.88),
    ],
  },
  {
    id: 'eagle-springs',
    name: 'Eagle Springs Solar + BESS',
    aliases: ['Eagle Springs Solar, LLC', 'Eagle Springs BESS, LLC'],
    type: 'solar', mw: 0, stage: 'construction', conf: 0.7,
    loc: { county: 'Reeves', zip: '79772', lng: -103.5, lat: 31.4, approx: true },
    events: [
      puctEvent('2026-08-07', 60091, 1, 'PGC registration (solar)', 'Application of Eagle Springs Solar, LLC for a Power Generation Company registration — required before energization.', 0.8),
      puctEvent('2026-08-07', 60090, 1, 'PGC registration (BESS)', 'Companion PGC registration for Eagle Springs BESS, LLC — solar and storage arms of the same site registering together.', 0.8),
      puctEvent('2026-08-07', 53385, 5281, 'Emergency Operations Plan filed (solar)', 'EOP filed in the standing EOP docket — an operational-readiness step.', 0.75),
      puctEvent('2026-08-07', 53385, 5280, 'Emergency Operations Plan filed (BESS)', 'EOP filed for the BESS arm on the same day.', 0.75),
    ],
  },
  {
    id: 'misae-3',
    name: 'Misae Solar III',
    aliases: ['Greenalia Solar Power Misae III, LLC'],
    type: 'solar', mw: 0, stage: 'fid', conf: 0.6,
    loc: { county: 'Childress', zip: '79201', lng: -100.2, lat: 34.43, approx: true },
    events: [
      puctEvent('2026-08-04', 54974, 464, 'EWG self-certification notice', 'Greenalia filed notice of self-certification of Exempt Wholesale Generator status — a step typically taken as financing and construction firm up. Sited near Greenalia’s existing Misae projects.', 0.7),
    ],
  },
  {
    id: 'mule-deer-solar',
    name: 'Mule Deer Solar',
    aliases: ['Mule Deer Solar LLC'],
    type: 'solar', mw: 0, stage: 'fel-2', conf: 0.5,
    loc: { county: 'Deaf Smith', zip: '79045', lng: -102.4, lat: 34.82, approx: true },
    events: [
      puctEvent('2026-08-05', 59818, 166, 'Direct testimony in Xcel CCN docket', 'Filed direct testimony and statement of position in the Xcel transmission CCN docket — a pre-construction developer protecting its site and interconnection path.', 0.6),
      puctEvent('2026-08-05', 59818, 145, 'Notice of appearance of counsel', 'Counsel appeared for Mule Deer Solar LLC in the same docket.', 0.55),
    ],
  },
  {
    id: 'valle-verde-solar',
    name: 'Valle Verde Solar',
    aliases: ['Valle Verde Solar LLC'],
    type: 'solar', mw: 0, stage: 'fel-2', conf: 0.5,
    loc: { county: 'Deaf Smith', zip: '79045', lng: -102.2, lat: 34.95, approx: true },
    events: [
      puctEvent('2026-08-05', 59818, 165, 'Statement of position in Xcel CCN docket', 'Valle Verde Solar LLC filed a statement of position in the Xcel transmission CCN docket — early-stage development signal in the Panhandle.', 0.6),
      puctEvent('2026-08-05', 59818, 147, 'Notice of appearance of counsel', 'Counsel appeared for Valle Verde Solar LLC.', 0.55),
    ],
  },
  {
    id: 'ap-solar-4',
    name: 'AP Solar 4',
    aliases: ['AP SOLAR 4, LLC'],
    type: 'solar', mw: 0, stage: 'cod', conf: 0.65,
    loc: { county: 'Coryell', zip: '76528', lng: -97.8, lat: 31.42, approx: true },
    events: [
      puctEvent('2026-08-05', 60078, 2, 'REC generator certification (updated)', 'Updated certification form for Renewable Energy Credit generator status.', 0.7),
      puctEvent('2026-08-04', 60027, 8, 'REC generator registration', 'Application for Renewable Energy Credit generator registration — typically filed at or near commercial operation.', 0.7),
    ],
  },
  {
    id: 'bdpu-nightfall',
    name: 'BDPU Solar Nightfall',
    aliases: ['BDPU SOLAR NIGHTFALL, LLC'],
    type: 'solar', mw: 0, stage: 'construction', conf: 0.55,
    loc: { county: 'Pecos', zip: '79735', lng: -102.9, lat: 30.88, approx: true },
    events: [
      puctEvent('2026-08-05', 60068, 2, 'PGC registration', 'Power Generation Company registration filed — pre-energization step.', 0.65),
    ],
  },
  {
    id: 'bee-branch',
    name: 'Bee Branch',
    aliases: ['BEE BRANCH IA LLC'],
    type: 'solar', mw: 0, stage: 'construction', conf: 0.5,
    loc: { county: 'Milam', zip: '76520', lng: -96.98, lat: 30.86, approx: true },
    events: [
      puctEvent('2026-08-07', 60049, 3, 'Amended PGC registration', 'Amended application for Power Generation Company registration.', 0.6),
      puctEvent('2026-08-03', 60049, 2, 'PGC application update letter', 'Letter updating the pending PGC registration application.', 0.55),
    ],
  },
  {
    id: 'hackberry-wind',
    name: 'Hackberry Wind',
    aliases: ['HACKBERRY WIND LLC'],
    type: 'wind', mw: 166, stage: 'cod', conf: 0.9,
    loc: { county: 'Shackelford', zip: '76430', lng: -99.3, lat: 32.73, approx: true },
    events: [
      puctEvent('2026-08-04', 59871, 16, 'Reply brief filed', 'Operating wind farm active in a contested PUCT docket — reply brief filed.', 0.8),
    ],
  },
  {
    id: 'pattern-gulf-wind',
    name: 'Gulf Wind',
    aliases: ['Pattern Gulf Wind LLC'],
    type: 'wind', mw: 283, stage: 'cod', conf: 0.9,
    loc: { county: 'Kenedy', zip: '78385', lng: -97.68, lat: 26.94, approx: true },
    events: [
      puctEvent('2026-08-03', 59962, 10, 'ERCOT response to complaint', 'ERCOT responded to the joint Pattern Gulf Wind / Logan’s Gap Wind complaint — operating assets in an active market dispute.', 0.8),
    ],
  },
  {
    id: 'logans-gap-wind',
    name: "Logan's Gap Wind",
    aliases: ["Logan's Gap Wind LLC"],
    type: 'wind', mw: 200, stage: 'cod', conf: 0.9,
    loc: { county: 'Comanche', zip: '76442', lng: -98.46, lat: 31.99, approx: true },
    events: [
      puctEvent('2026-08-03', 59962, 11, 'ERCOT response to complaint (confidential)', 'Confidential companion filing in the same complaint docket.', 0.8),
    ],
  },
];

// ---- expand to the GraphQL response shape ----
const stageById = Object.fromEntries(STAGES.map((s) => [s.id, s]));
const typeById = Object.fromEntries(PROJECT_TYPES.map((t) => [t.id, t]));
const sourceById = Object.fromEntries(SOURCES.map((s) => [s.id, s]));

const freshCutoff = new Date(new Date(GENERATED_AT).getTime() - FRESHNESS_DAYS * 86400000)
  .toISOString()
  .slice(0, 10);

const projects = PROJECTS.map((p) => {
  const events = [...p.events].sort((a, b) => (a.occurredOn < b.occurredOn ? 1 : -1));
  const latest = events[0]?.occurredOn ?? null;
  return {
    id: p.id,
    name: p.name,
    aliases: p.aliases,
    capacityMW: p.mw,
    stageConfidence: p.conf,
    latestActivityAt: latest,
    isNew: latest !== null && latest >= freshCutoff,
    projectType: typeById[p.type],
    stage: stageById[p.stage],
    location: {
      county: p.loc.county,
      state: 'TX',
      postalCode: p.loc.zip,
      coordinate: { longitude: p.loc.lng, latitude: p.loc.lat },
    },
    events: events.map((e) => ({
      id: e.id,
      occurredOn: e.occurredOn,
      title: e.title,
      summary: e.summary,
      confidence: e.confidence,
      source: sourceById[e.sourceId],
      reference: e.reference
        ? { mimeType: null, publishedAt: null, ...e.reference }
        : null,
    })),
  };
}).sort((a, b) => b.capacityMW - a.capacityMW);

const stageBuckets = STAGES.map((stage) => {
  const inStage = projects.filter((p) => p.stage.id === stage.id);
  return {
    stage,
    projectCount: inStage.length,
    newProjectCount: inStage.filter((p) => p.isNew).length,
    totalCapacityMW: inStage.reduce((s, p) => s + p.capacityMW, 0),
    averageConfidence: inStage.length
      ? inStage.reduce((s, p) => s + p.stageConfidence, 0) / inStage.length
      : 0,
  };
});

const earlyStages = new Set(['concept', 'fel-1', 'fel-2']);
const payload = {
  data: {
    radarPage: {
      schemaVersion: '1.0',
      generatedAt: GENERATED_AT,
      freshnessWindowDays: FRESHNESS_DAYS,
      page: {
        id: 'tx-radar',
        title: 'TX Radar',
        subtitle: 'PROJECT INTELLIGENCE',
        defaultLensId: 'all',
        scheduleUrl: null,
      },
      map: {
        center: { longitude: -98.9, latitude: 30.9 },
        zoom: 5.35,
        pitch: 0,
        styleUrl: 'mapbox://styles/mapbox/light-v11',
      },
      stages: STAGES,
      sources: SOURCES,
      projectTypes: PROJECT_TYPES,
      lenses: LENSES,
      summary: {
        projectCount: projects.length,
        totalCapacityMW: projects.reduce((s, p) => s + p.capacityMW, 0),
        preFeedCount: projects.filter((p) => earlyStages.has(p.stage.id)).length,
        newProjectCount: projects.filter((p) => p.isNew).length,
        lastSuccessfulSyncAt: GENERATED_AT,
      },
      stageBuckets,
      projects,
    },
  },
};

const out = resolve(dirname(fileURLToPath(import.meta.url)), '../public/page-data.json');
writeFileSync(out, JSON.stringify(payload, null, 2) + '\n');
console.log(`wrote ${out}: ${projects.length} projects, ${projects.reduce((s, p) => s + p.events.length, 0)} events`);
