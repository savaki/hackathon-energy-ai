// TX Radar sample dataset — realistic ERCOT-style projects
export const STAGES = ['Concept', 'FEL-1', 'FEL-2 / pre-FEED', 'FEED', 'IA signed', 'FID', 'Construction', 'COD'];
export const STAGE_COLORS = ['#d4a057', '#cc9a5f', '#c4916a', '#a87a58', '#5289a0', '#47789f', '#4a9c6e', '#35835a'];
export const SOURCE_COLORS = { ERCOT: '#5289a0', PUCT: '#a87a58', TCEQ: '#4a9c6e', FERC: '#7c6b9a', COUNTY: '#c4916a', PRESS: '#c45a4a', EARNINGS: '#d4a057' };
export const TYPE_LABELS = { gas: 'Gas-to-power', btm: 'BTM data center', battery: 'Storage', solar: 'Solar + storage' };

export const PROJECTS = [
  { id: 1, name: 'Wolf Hollow Repower', aka: ['WH II Genco LLC'], type: 'gas', mw: 720, stage: 3, conf: 0.88, county: 'Hood', zip: '76048', lng: -97.79, lat: 32.43, events: [
    { date: '2026-07-28', source: 'ERCOT', title: 'GIS report: study phase advanced', note: 'INR 24INR0451 shows full interconnection study underway.', conf: 0.92, reference: { label: 'ERCOT GIS reports · 24INR0451', documentId: '24INR0451', url: 'https://www.ercot.com/gridinfo/resource' } },
    { date: '2026-06-10', source: 'TCEQ', title: 'Air permit amendment filed', note: 'NSR permit amendment for two new frames, filed by WH II Genco LLC.', conf: 0.85, reference: { label: 'TCEQ air-permit record', url: 'https://www.tceq.texas.gov/permitting/air/air_status_permits.html' } },
    { date: '2026-03-02', source: 'PRESS', title: 'Turbine order announced', note: 'OEM release names Wolf Hollow site in H-class order backlog.', conf: 0.8 },
  ]},
  { id: 2, name: 'Bastrop Energy Center', aka: ['Colorado Bend Holdings II LLC'], type: 'gas', mw: 455, stage: 2, conf: 0.74, county: 'Bastrop', zip: '78602', lng: -97.32, lat: 30.11, events: [
    { date: '2026-07-15', source: 'PUCT', title: 'Interchange filing', note: 'Docket 57-0812 references Colorado Bend Holdings II — CCN inquiry.', conf: 0.78, reference: { label: 'PUCT Interchange · 57-0812', documentId: '57-0812', url: 'https://interchange.puc.texas.gov/' } },
    { date: '2026-05-22', source: 'COUNTY', title: 'Commissioners court agenda', note: 'Tax abatement discussion for unnamed 400+ MW generation facility.', conf: 0.6 },
    { date: '2026-02-14', source: 'ERCOT', title: 'New RIOO interconnection request', note: 'Screening study requested, Bastrop county POI.', conf: 0.9 },
  ]},
  { id: 3, name: 'Permian Basin BTM Campus', aka: ['Stargate West LLC', 'Ector Digital Infra LP'], type: 'btm', mw: 900, stage: 1, conf: 0.62, county: 'Ector', zip: '79762', lng: -102.37, lat: 31.85, events: [
    { date: '2026-08-01', source: 'COUNTY', title: 'Ector Co. plat application', note: '640-acre industrial plat filed by Stargate West LLC.', conf: 0.55 },
    { date: '2026-06-30', source: 'PRESS', title: 'Project-finance chatter', note: 'Term-sheet reported for behind-the-meter compute campus near Odessa.', conf: 0.5 },
    { date: '2026-05-18', source: 'TCEQ', title: 'PBR registration', note: 'Permit-by-rule for temporary gen filed under Ector Digital Infra LP.', conf: 0.7 },
  ]},
  { id: 4, name: 'Cedar Creek Storage', aka: ['CC BESS I LLC'], type: 'battery', mw: 300, stage: 4, conf: 0.91, county: 'Kaufman', zip: '75142', lng: -96.29, lat: 32.58, events: [
    { date: '2026-07-08', source: 'ERCOT', title: 'IA executed', note: 'GIS report flips status to IA signed; COD listed 2027-Q4.', conf: 0.95 },
    { date: '2026-04-11', source: 'PUCT', title: 'Registration filing', note: 'PGC registration for CC BESS I LLC.', conf: 0.88 },
  ]},
  { id: 5, name: 'Matagorda CCGT', aka: ['Lone Star Power Partners LLC'], type: 'gas', mw: 1100, stage: 5, conf: 0.93, county: 'Matagorda', zip: '77414', lng: -95.99, lat: 29.02, events: [
    { date: '2026-07-30', source: 'EARNINGS', title: 'Q2 call: FID confirmed', note: 'Developer reaffirms 2029 COD; EPC contract signed.', conf: 0.94 },
    { date: '2026-06-02', source: 'PRESS', title: 'EPC award announced', note: 'Full-scope EPC award names Matagorda site.', conf: 0.9 },
    { date: '2026-01-20', source: 'FERC', title: 'eLibrary: gas lateral filing', note: 'Pipeline lateral certificate application references plant load.', conf: 0.82, reference: { label: 'FERC eLibrary filing', url: 'https://elibrary.ferc.gov/eLibrary/search' } },
    { date: '2025-10-05', source: 'ERCOT', title: 'IA signed', note: 'Interconnection agreement executed per GIS report.', conf: 0.95 },
  ]},
  { id: 6, name: 'Abilene AI Park', aka: ['Taurus Compute Holdings LLC'], type: 'btm', mw: 650, stage: 3, conf: 0.79, county: 'Taylor', zip: '79601', lng: -99.73, lat: 32.45, events: [
    { date: '2026-07-19', source: 'TCEQ', title: 'Air permit application', note: 'NSR application for on-site gen, Taurus Compute Holdings.', conf: 0.84 },
    { date: '2026-05-29', source: 'COUNTY', title: 'Water agreement on agenda', note: 'Taylor Co. discusses industrial water supply MOU.', conf: 0.62 },
    { date: '2026-03-15', source: 'PRESS', title: 'Hyperscaler lease reported', note: 'Trade press links campus to anchor compute tenant.', conf: 0.68 },
  ]},
  { id: 7, name: 'Brazos Bend Peakers', aka: ['BB Flex Gen LLC'], type: 'gas', mw: 380, stage: 0, conf: 0.51, county: 'Fort Bend', zip: '77461', lng: -95.81, lat: 29.4, events: [
    { date: '2026-08-04', source: 'COUNTY', title: 'Pre-application meeting', note: 'Fort Bend development office logs pre-app for gen site.', conf: 0.48 },
    { date: '2026-07-01', source: 'ERCOT', title: 'Screening study request', note: 'New RIOO entry, no POI confirmed.', conf: 0.65 },
  ]},
  { id: 8, name: 'Hays Energy Expansion', aka: ['Hays En LP'], type: 'gas', mw: 210, stage: 6, conf: 0.96, county: 'Hays', zip: '78666', lng: -97.9, lat: 29.9, events: [
    { date: '2026-06-20', source: 'PRESS', title: 'Construction milestone', note: 'Foundations complete; commissioning slated 2027-Q1.', conf: 0.9 },
    { date: '2025-09-12', source: 'ERCOT', title: 'Construction start', note: 'GIS status: under construction.', conf: 0.97 },
  ]},
  { id: 9, name: 'Panhandle Repower + Storage', aka: ['Carson Grid Assets LLC'], type: 'battery', mw: 240, stage: 2, conf: 0.7, county: 'Carson', zip: '79068', lng: -101.38, lat: 35.35, events: [
    { date: '2026-07-25', source: 'ERCOT', title: 'GIS: feasibility complete', note: 'Co-located BESS addition at existing wind POI.', conf: 0.86 },
    { date: '2026-04-30', source: 'PUCT', title: 'Docket reference', note: 'Transmission upgrade docket cites Carson Grid Assets.', conf: 0.66 },
  ]},
  { id: 10, name: 'Corpus Christi H2-Ready CCGT', aka: ['Nueces Power Dev LLC'], type: 'gas', mw: 850, stage: 1, conf: 0.64, county: 'Nueces', zip: '78407', lng: -97.55, lat: 27.83, events: [
    { date: '2026-07-11', source: 'FERC', title: 'Gas supply precedent agreement', note: 'eLibrary filing shows firm transport tied to Nueces Power Dev.', conf: 0.72 },
    { date: '2026-05-06', source: 'ERCOT', title: 'RIOO request', note: 'Screening study, 850 MW thermal, Nueces county.', conf: 0.88 },
    { date: '2026-03-27', source: 'PRESS', title: 'Site option reported', note: 'Port-adjacent parcel under option, hydrogen-ready design claimed.', conf: 0.45 },
  ]},
  { id: 11, name: 'Temple Data Exchange', aka: ['Bell Compute Partners LLC'], type: 'btm', mw: 480, stage: 4, conf: 0.87, county: 'Bell', zip: '76501', lng: -97.34, lat: 31.1, events: [
    { date: '2026-06-25', source: 'ERCOT', title: 'IA executed (BTM net)', note: 'Behind-the-meter config with 120 MW export IA.', conf: 0.9 },
    { date: '2026-02-09', source: 'TCEQ', title: 'Air permit issued', note: 'On-site recip fleet permitted, Bell Compute Partners.', conf: 0.92 },
  ]},
  { id: 12, name: 'RGV Solar + Storage', aka: ['Hidalgo Sun I LLC'], type: 'solar', mw: 400, stage: 6, conf: 0.95, county: 'Hidalgo', zip: '78570', lng: -98.16, lat: 26.3, events: [
    { date: '2026-05-14', source: 'ERCOT', title: 'Under construction', note: 'GIS status change; COD 2026-Q4.', conf: 0.96 },
    { date: '2025-11-03', source: 'PRESS', title: 'Financing closed', note: 'Tax-equity close announced for Hidalgo Sun I.', conf: 0.9 },
  ]},
  { id: 13, name: 'Big Spring Flex Gen', aka: ['Howard Peaking LLC'], type: 'gas', mw: 320, stage: 0, conf: 0.46, county: 'Howard', zip: '79720', lng: -101.47, lat: 32.25, events: [
    { date: '2026-08-03', source: 'ERCOT', title: 'New screening request', note: 'RIOO entry, thermal, Howard county POI.', conf: 0.6 },
  ]},
  { id: 14, name: 'San Jacinto Battery Park', aka: ['SJ Storage Holdings LLC'], type: 'battery', mw: 500, stage: 5, conf: 0.92, county: 'Harris', zip: '77015', lng: -95.16, lat: 29.79, events: [
    { date: '2026-07-22', source: 'PRESS', title: 'FID announced', note: 'Sponsor press release; NTP issued to BOP contractor.', conf: 0.93 },
    { date: '2026-03-18', source: 'ERCOT', title: 'IA signed', note: 'GIS report status change.', conf: 0.95 },
  ]},
  { id: 15, name: 'Waco Reliability Project', aka: ['McLennan GenCo LLC'], type: 'gas', mw: 275, stage: 2, conf: 0.68, county: 'McLennan', zip: '76701', lng: -97.15, lat: 31.55, events: [
    { date: '2026-07-05', source: 'PUCT', title: 'CCN-adjacent filing', note: 'Docket 57-1104 mentions McLennan GenCo reliability need.', conf: 0.7 },
    { date: '2026-04-21', source: 'COUNTY', title: 'Agenda item', note: 'Infrastructure agreement discussion, unnamed generation project.', conf: 0.55 },
  ]},
  { id: 16, name: 'Loving County BTM Compute', aka: ['Delaware Basin Digital LLC', 'DB Power SPV II'], type: 'btm', mw: 1200, stage: 0, conf: 0.44, county: 'Loving', zip: '79754', lng: -103.55, lat: 31.7, events: [
    { date: '2026-08-05', source: 'PRESS', title: 'Land assemblage reported', note: '2,100 acres optioned near gas processing; flare-gas-to-compute thesis.', conf: 0.4 },
    { date: '2026-07-12', source: 'TCEQ', title: 'PBR registration', note: 'Temporary generation, DB Power SPV II.', conf: 0.62 },
  ]},
  { id: 17, name: 'Victoria Port Power', aka: ['VPP Genco LLC'], type: 'gas', mw: 540, stage: 3, conf: 0.81, county: 'Victoria', zip: '77901', lng: -96.99, lat: 28.8, events: [
    { date: '2026-06-17', source: 'ERCOT', title: 'Full study underway', note: 'GIS report: facility study initiated.', conf: 0.9 },
    { date: '2026-04-02', source: 'TCEQ', title: 'NSR application', note: 'Air permit application, VPP Genco LLC.', conf: 0.85 },
  ]},
  { id: 18, name: 'Denton Peaker Modernization', aka: ['DME'], type: 'gas', mw: 190, stage: 7, conf: 0.98, county: 'Denton', zip: '76205', lng: -97.13, lat: 33.21, events: [
    { date: '2026-05-01', source: 'ERCOT', title: 'COD achieved', note: 'Commercial operations declared.', conf: 0.99 },
  ]},
  { id: 19, name: 'Midlothian Grid Storage', aka: ['Ellis BESS Partners LLC'], type: 'battery', mw: 350, stage: 6, conf: 0.94, county: 'Ellis', zip: '76065', lng: -96.99, lat: 32.48, events: [
    { date: '2026-06-08', source: 'ERCOT', title: 'Under construction', note: 'GIS status change; COD 2027-Q1.', conf: 0.96 },
  ]},
  { id: 20, name: 'Laredo Border Energy Hub', aka: ['Webb Energy Dev LLC'], type: 'gas', mw: 410, stage: 1, conf: 0.58, county: 'Webb', zip: '78045', lng: -99.44, lat: 27.6, events: [
    { date: '2026-07-27', source: 'ERCOT', title: 'RIOO screening request', note: 'Thermal, Webb county, export-adjacent load thesis.', conf: 0.75 },
    { date: '2026-06-14', source: 'COUNTY', title: 'Webb Co. agenda', note: 'Foreign-trade-zone discussion references energy hub.', conf: 0.5 },
  ]},
  { id: 21, name: 'Sweetwater Compute Ranch', aka: ['Nolan Digital LP'], type: 'btm', mw: 750, stage: 2, conf: 0.71, county: 'Nolan', zip: '79556', lng: -100.4, lat: 32.47, events: [
    { date: '2026-07-31', source: 'TCEQ', title: 'Air permit application', note: 'On-site gen fleet, Nolan Digital LP.', conf: 0.82, reference: { label: 'TCEQ air-permit record', url: 'https://www.tceq.texas.gov/permitting/air/air_status_permits.html' } },
    { date: '2026-05-09', source: 'ERCOT', title: 'GIS: feasibility complete', note: 'Net-export config at legacy wind POI.', conf: 0.87 },
    { date: '2026-02-26', source: 'EARNINGS', title: 'Developer call mention', note: '"West Texas compute campus" on FEL-2 timeline.', conf: 0.6 },
  ]},
  { id: 22, name: 'Port Arthur Cogen Uprate', aka: ['Jefferson Cogen LLC'], type: 'gas', mw: 300, stage: 4, conf: 0.89, county: 'Jefferson', zip: '77640', lng: -94.02, lat: 29.93, events: [
    { date: '2026-06-29', source: 'ERCOT', title: 'IA amendment executed', note: 'Uprate reflected in GIS report.', conf: 0.93 },
    { date: '2026-03-08', source: 'FERC', title: 'QF recertification', note: 'eLibrary filing, Jefferson Cogen LLC.', conf: 0.85 },
  ]},
];
