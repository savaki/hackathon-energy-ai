// Thin GraphQL client for the Go app on the same origin. Vite proxies
// /graphql to the Go dev server, so this works in dev and production alike.
// Cookies must ride along: the anonymous user id the server issues is what
// makes per-user state (watch lists) work without a login.
export async function gql<T>(query: string, variables?: Record<string, unknown>): Promise<T> {
  const res = await fetch('/graphql', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    credentials: 'same-origin',
    body: JSON.stringify({ query, variables }),
  });
  if (!res.ok) throw new Error(`graphql: ${res.status}`);
  const body = await res.json();
  if (Array.isArray(body.errors) && body.errors.length) {
    throw new Error(body.errors[0]?.message ?? 'graphql error');
  }
  return body.data as T;
}
