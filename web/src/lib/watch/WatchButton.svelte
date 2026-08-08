<script lang="ts">
  import { isPending, isWatching, loadWatches, toggleWatch } from './store.svelte';

  // `light` renders for a dark/photographic background (the project hero).
  let {
    projectId,
    projectName = '',
    light = false,
  }: { projectId: string; projectName?: string; light?: boolean } = $props();

  loadWatches();

  const on = $derived(isWatching(projectId));
  const busy = $derived(isPending(projectId));
</script>

<button
  onclick={() => toggleWatch(projectId, projectName)}
  disabled={busy}
  aria-pressed={on}
  title={on ? 'Stop watching this project' : 'Watch this project for new filings'}
  style="display:inline-flex;align-items:center;gap:7px;font-family:'DM Sans',sans-serif;font-size:13px;font-weight:500;padding:7px 14px;border-radius:8px;cursor:{busy ? 'progress' : 'pointer'};opacity:{busy ? 0.65 : 1};transition:background .15s,border-color .15s;
    border:1px solid {on ? '#c4916a' : light ? 'rgba(255,255,255,.35)' : 'rgba(0,0,0,.1)'};
    background:{on ? 'rgba(196,145,106,.12)' : light ? 'rgba(255,255,255,.92)' : '#fff'};
    color:{on ? '#a87a58' : '#2c2825'}"
>
  <span style="font-size:14px;line-height:1;color:{on ? '#c4916a' : 'inherit'}">{on ? '★' : '☆'}</span>
  {on ? 'Watching' : 'Watch'}
</button>
