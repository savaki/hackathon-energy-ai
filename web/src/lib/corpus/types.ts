// Types for /data/corpus.json — what the graph was built from, measured by
// pipeline/build_corpus.py (shape of web/graphql/corpus-query.graphql).

export interface RawRoot {
  label: string;
  bytes: number;
  fileCount: number;
}

export interface Corpus {
  generatedAt: string;
  /** null when the pipeline ran without the crawler input tree mounted. */
  raw: { bytes: number; fileCount: number; roots: RawRoot[] } | null;
  records: {
    observationCount: number;
    sourceCount: number;
    datasetCount: number;
    earliestActivityOn: string | null;
    latestActivityOn: string | null;
  };
  graph: {
    edgeCount: number;
    ownershipEdgeCount: number;
    crossSourceMerges: number;
    projectCount: number;
    companyCount: number;
    speakerCount: number;
    sessionCount: number;
    eventCount: number;
  };
  sources: {
    id: string;
    label: string;
    color: string;
    homepageUrl: string | null;
    recordCount: number;
    datasetCount: number;
  }[];
}

let cached: Promise<Corpus> | null = null;

/** Loads the provenance payload once per page load; every view shares it. */
export function loadCorpus(): Promise<Corpus> {
  cached ??= fetch('/data/corpus.json')
    .then(async (res) => {
      // The Go webapp and Vite both fall back to index.html for missing paths,
      // so a missing payload arrives as 200 text/html rather than a 404.
      if (!res.ok || !(res.headers.get('content-type') ?? '').includes('json')) {
        throw new Error(`corpus.json unavailable (${res.status})`);
      }
      const body = await res.json();
      return body.data.corpus as Corpus;
    })
    .catch((e) => {
      cached = null; // let a later view retry
      throw e;
    });
  return cached;
}

export function fmtBytes(bytes: number): string {
  if (bytes >= 1e9) return `${(bytes / 1e9).toFixed(1)} GB`;
  if (bytes >= 1e6) return `${Math.round(bytes / 1e6)} MB`;
  return `${Math.round(bytes / 1e3)} KB`;
}

export function fmtCount(n: number): string {
  return n.toLocaleString();
}

export function fmtYear(iso: string | null): string {
  return iso ? iso.slice(0, 4) : '—';
}
