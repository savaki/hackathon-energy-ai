// Shared watch-list state. The list lives server-side in DynamoDB, keyed by
// the anonymous user cookie; this module keeps one client-side copy so the
// star on a project page and the /watching page never disagree.
import { gql } from '../api';

export interface Watch {
  projectId: string;
  projectName: string;
  createdAt: string;
}

export const watchList = $state({
  items: [] as Watch[],
  loaded: false,
  error: null as string | null,
  /** project ids with an in-flight toggle, so buttons can show progress. */
  pending: [] as string[],
});

const WATCHES_QUERY = `{ watches { projectId projectName createdAt } }`;
const WATCH_MUTATION = `mutation ($projectId: ID!, $projectName: String) {
  watchProject(projectId: $projectId, projectName: $projectName) { projectId projectName createdAt }
}`;
const UNWATCH_MUTATION = `mutation ($projectId: ID!) { unwatchProject(projectId: $projectId) }`;

let inFlight: Promise<void> | null = null;

/** Fetches the watch list once; concurrent callers share the same request. */
export function loadWatches(force = false): Promise<void> {
  if (inFlight) return inFlight;
  if (watchList.loaded && !force) return Promise.resolve();
  inFlight = gql<{ watches: Watch[] }>(WATCHES_QUERY)
    .then(({ watches }) => {
      watchList.items = watches;
      watchList.error = null;
    })
    .catch((e) => {
      watchList.error = String(e);
    })
    .finally(() => {
      watchList.loaded = true;
      inFlight = null;
    });
  return inFlight;
}

export function isWatching(projectId: string): boolean {
  return watchList.items.some((w) => w.projectId === projectId);
}

export function isPending(projectId: string): boolean {
  return watchList.pending.includes(projectId);
}

/**
 * Adds or removes a watch, updating the local list first so the star responds
 * immediately and rolling back if the server rejects the change.
 */
export async function toggleWatch(projectId: string, projectName = ''): Promise<void> {
  if (isPending(projectId)) return;
  const previous = watchList.items;
  const watching = isWatching(projectId);

  watchList.pending = [...watchList.pending, projectId];
  watchList.items = watching
    ? watchList.items.filter((w) => w.projectId !== projectId)
    : [{ projectId, projectName, createdAt: new Date().toISOString() }, ...watchList.items];

  try {
    if (watching) {
      await gql(UNWATCH_MUTATION, { projectId });
    } else {
      const { watchProject } = await gql<{ watchProject: Watch }>(WATCH_MUTATION, { projectId, projectName });
      watchList.items = [watchProject, ...watchList.items.filter((w) => w.projectId !== projectId)];
    }
    watchList.error = null;
    watchList.loaded = true;
  } catch (e) {
    watchList.items = previous;
    watchList.error = String(e);
  } finally {
    watchList.pending = watchList.pending.filter((id) => id !== projectId);
  }
}
