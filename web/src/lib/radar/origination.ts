// Types + loader for the origination-data.json payload (joined opportunities feed).
export interface OriginationCensus {
  observation_to_project: number;
  project_to_company: number;
  cross_source_merges: number;
  ferc_ownership_edges_kept: number;
  speaker_to_company: number;
  speaker_to_session: number;
  opportunities: number;
  total: number;
  [key: string]: number;
}

export interface OriginationOpportunity {
  speaker_id: string;
  speaker_name: string;
  title: string;
  company: string;
  session: string | null;
  project_id: string;
  project_name: string;
  stage: string;
  capacity_mw: number;
  county: string;
  path: string[];
  reason: string | null;
  score: number;
  event_slug: string;
}

export interface OriginationEvent {
  slug: string;
  name: string;
  starts_at: string;
  opportunities: OriginationOpportunity[];
}

export interface OriginationData {
  generatedAt: string;
  census: OriginationCensus;
  events: OriginationEvent[];
}

export async function loadOrigination(): Promise<OriginationData> {
  const res = await fetch('/origination-data.json');
  if (!res.ok) throw new Error(`origination-data.json: ${res.status}`);
  const data = (await res.json()) as OriginationData;
  // The feed can repeat a (speaker, project) pair; the panel keys its each
  // block on that pair, so keep the first occurrence of each.
  for (const event of data.events) {
    const seen = new Set<string>();
    event.opportunities = event.opportunities.filter((o) => {
      const key = o.speaker_id + o.project_id;
      if (seen.has(key)) return false;
      seen.add(key);
      return true;
    });
  }
  return data;
}
