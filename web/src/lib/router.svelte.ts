// Minimal path router. The Go webapp falls back to index.html for pathless
// routes, so clean paths work in production without server changes.
export const route = $state({ path: window.location.pathname });

export function navigate(path: string) {
  if (path === route.path) return;
  history.pushState({}, '', path);
  route.path = path;
  window.scrollTo(0, 0);
}

// Intercept clicks on internal links so <a href="/..."> stays a real link
// (middle-click, copy address) but routes client-side on plain left click.
export function link(node: HTMLElement) {
  function onClick(e: MouseEvent) {
    if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
    const a = (e.target as HTMLElement).closest('a');
    if (!a) return;
    const href = a.getAttribute('href');
    if (!href || !href.startsWith('/')) return;
    e.preventDefault();
    navigate(href);
  }
  node.addEventListener('click', onClick);
  return { destroy: () => node.removeEventListener('click', onClick) };
}

window.addEventListener('popstate', () => {
  route.path = window.location.pathname;
});
