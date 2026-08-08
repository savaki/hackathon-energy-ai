// Types for /data/projects/<id>.json (shape of web/graphql/project-detail-query.graphql).
import type { Coordinate, Source, Stage } from '../radar/types';

export type Provenance = 'STATED' | 'INFERRED';
export type ConfidenceBand = 'HIGH' | 'MED' | 'LOW';

export interface Reference {
  label: string;
  url: string | null;
}

export interface Identity {
  name: string;
  color: string;
  systems: string; // e.g. "ERCOT · PUCT"
}

export interface StageEvidence {
  polarity: '+' | '-';
  text: string;
  reference: Reference | null;
  occurredOn: string | null;
}

export interface DetailEvent {
  id: string;
  occurredOn: string; // ISO date
  source: Source;
  title: string;
  summary: string;
  asAlias: string | null; // set when the filing used a different identity
  triggeredStage: string | null; // stage label this event triggered, if any
  reference: Reference | null;
}

export interface KeyFact {
  label: string;
  value: string;
  note: string | null;
  provenance: Provenance;
  confidence: ConfidenceBand | null; // for INFERRED facts
  citation: Reference | null;
}

export interface StageTransition {
  occurredOn: string; // ISO date (month precision fine)
  fromStage: string;
  toStage: string;
  trigger: string;
  isCurrent: boolean;
}

export interface ProjectDetail {
  id: string;
  name: string;
  stage: Stage;
  stageConfidence: number;
  confidenceLabel: string; // "High confidence"
  county: string;
  state: string;
  coordinate: Coordinate | null; // site (or county-approximate) location
  capacityMW: number;
  techLabel: string; // "Natural gas · 2×1 combined cycle"
  queueId: string | null; // "ERCOT 25INR0482"
  sourcesRefreshedAt: string;
  identities: Identity[];
  matchSignals: string[];
  stageEvidence: StageEvidence[];
  events: DetailEvent[]; // chronological, oldest first
  keyFacts: KeyFact[];
  stageHistory: StageTransition[];
}

// Hand-curated dossiers are filed under readable slugs; the generated graph
// keys projects by content hash. Map hash -> slug so the map's "Full story"
// link reaches the curated story instead of the synthesized fallback.
const CURATED: Record<string, string> = {
  prj_274243d9: 'thunder-bird-1',
  prj_e5a0ef82: 'cedar-bayou-5',
  prj_748024b0: 'tolivar-phase-2',
  prj_0e3a0a80: 'fermi-matador',
  prj_6e516c10: 'fermi-matador',
  prj_fef61ae8: 'fermi-matador',
  prj_d1bf3955: 'kilby-bess',
  prj_fd63db9d: 'kilby-bess',
};

export async function loadProjectDetail(id: string): Promise<ProjectDetail> {
  const res = await fetch(`/data/projects/${CURATED[id] ?? id}.json`);
  // Both the Vite dev server and the Go webapp fall back to index.html for
  // missing paths, so "not found" arrives as 200 text/html — not a 404.
  if (res.ok && (res.headers.get('content-type') ?? '').includes('json')) {
    const body = await res.json();
    return body.data.project as ProjectDetail;
  }
  if (!res.ok && res.status !== 404) throw new Error(`project ${id}: ${res.status}`);
  // No curated dossier yet — synthesize a basic story from the radar dataset.
  const { loadRadarPage } = await import('../radar/types');
  const page = await loadRadarPage();
  const p = page.projects.find((x) => x.id === id);
  if (!p) throw new Error(`unknown project: ${id}`);
  return {
    id: p.id,
    name: p.name,
    stage: p.stage,
    stageConfidence: p.stageConfidence,
    confidenceLabel:
      p.stageConfidence >= 0.8 ? 'High confidence' : p.stageConfidence >= 0.55 ? 'Medium confidence' : 'Low confidence',
    county: p.location.county,
    state: p.location.state,
    coordinate: p.location.coordinate,
    capacityMW: p.capacityMW,
    techLabel: p.projectType.label,
    queueId: null,
    sourcesRefreshedAt: page.summary.lastSuccessfulSyncAt,
    identities: p.aliases.map((name) => ({ name, color: '#5289a0', systems: 'FILINGS' })),
    matchSignals: [],
    stageEvidence: p.events.slice(0, 3).map((e) => ({
      polarity: '+' as const,
      text: e.title,
      occurredOn: e.occurredOn,
      reference: e.reference ? { label: e.reference.label, url: e.reference.url } : null,
    })),
    events: [...p.events]
      .sort((a, b) => a.occurredOn.localeCompare(b.occurredOn))
      .map((e) => ({
        id: e.id,
        occurredOn: e.occurredOn,
        source: e.source,
        title: e.title,
        summary: e.summary,
        asAlias: null,
        triggeredStage: null,
        reference: e.reference ? { label: e.reference.label, url: e.reference.url } : null,
      })),
    keyFacts: [
      { label: 'Capacity', value: p.capacityMW > 0 ? `${p.capacityMW.toLocaleString()} MW` : 'not stated', note: null, provenance: 'STATED', confidence: null, citation: null },
      { label: 'County', value: `${p.location.county} County, ${p.location.state}`, note: null, provenance: 'STATED', confidence: null, citation: null },
      { label: 'Latest activity', value: p.latestActivityAt ?? '—', note: null, provenance: 'STATED', confidence: null, citation: null },
    ],
    stageHistory: [
      { occurredOn: p.latestActivityAt ?? '2026-01-01', fromStage: '—', toStage: p.stage.label, trigger: 'Latest classified filing', isCurrent: true },
    ],
  };
}

const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];

export function fmtDay(iso: string): { top: string; bottom: string } {
  const d = new Date(iso + 'T00:00:00');
  return { top: `${MONTHS[d.getMonth()]} ${d.getDate()}`, bottom: String(d.getFullYear()) };
}

export function fmtMonth(iso: string): string {
  const d = new Date(iso + 'T00:00:00');
  return `${MONTHS[d.getMonth()]} ${d.getFullYear()}`;
}

export function fmtFull(iso: string): string {
  const d = new Date(iso + 'T00:00:00');
  return `${MONTHS[d.getMonth()]} ${d.getDate()}, ${d.getFullYear()}`;
}
