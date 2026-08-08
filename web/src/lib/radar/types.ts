// Types for the page-data.json payload (shape of page-query.graphql response).
export interface Stage {
  id: string;
  label: string;
  shortLabel: string;
  order: number;
  color: string;
}

export interface Source {
  id: string;
  label: string;
  color: string;
  homepageUrl?: string | null;
}

export interface ProjectType {
  id: string;
  label: string;
}

export interface Lens {
  id: string;
  label: string;
  projectTypeIds: string[];
}

export interface Coordinate {
  longitude: number;
  latitude: number;
}

export interface ProjectEvent {
  id: string;
  occurredOn: string;
  title: string;
  summary: string;
  confidence: number;
  source: Source;
  reference: {
    label: string;
    url: string;
    documentId?: string | null;
    mimeType?: string | null;
    publishedAt?: string | null;
  } | null;
}

export interface Project {
  id: string;
  name: string;
  aliases: string[];
  capacityMW: number;
  stageConfidence: number;
  latestActivityAt: string | null;
  isNew: boolean;
  projectType: ProjectType;
  stage: Stage;
  location: {
    county: string;
    state: string;
    postalCode: string;
    coordinate: Coordinate;
  };
  events: ProjectEvent[];
}

export interface RadarPage {
  schemaVersion: string;
  generatedAt: string;
  freshnessWindowDays: number;
  page: {
    id: string;
    title: string;
    subtitle: string;
    defaultLensId: string;
    scheduleUrl?: string | null;
  };
  map: {
    center: Coordinate;
    zoom: number;
    pitch: number;
    styleUrl: string;
  };
  stages: Stage[];
  sources: Source[];
  projectTypes: ProjectType[];
  lenses: Lens[];
  summary: {
    projectCount: number;
    totalCapacityMW: number;
    preFeedCount: number;
    newProjectCount: number;
    lastSuccessfulSyncAt: string;
  };
  stageBuckets: {
    stage: Stage;
    projectCount: number;
    newProjectCount: number;
    totalCapacityMW: number;
    averageConfidence: number;
  }[];
  projects: Project[];
}

export async function loadRadarPage(): Promise<RadarPage> {
  const res = await fetch('/page-data.json');
  if (!res.ok) throw new Error(`page-data.json: ${res.status}`);
  const body = await res.json();
  const page = body.data.radarPage as RadarPage;
  // The generated feed can repeat a project id; keyed each blocks require
  // unique ids, so keep the first occurrence of each.
  const seen = new Set<string>();
  page.projects = page.projects.filter((p) => {
    const key = String(p.id);
    if (seen.has(key)) return false;
    seen.add(key);
    return true;
  });
  return page;
}

export function soft(hex: string, alpha: number): string {
  return (
    hex +
    Math.round(alpha * 255)
      .toString(16)
      .padStart(2, '0')
  );
}
