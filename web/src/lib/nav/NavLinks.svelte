<script lang="ts">
  import { route } from '../router.svelte';

  // Top-level sections; the parent must have use:link for client-side routing.
  let { compact = false }: { compact?: boolean } = $props();

  const items = [
    { href: '/', label: 'Radar', match: (p: string) => p === '/' || p.startsWith('/radar') },
    { href: '/signal', label: 'Conferences', match: (p: string) => p.startsWith('/signal') },
    { href: '/meet', label: 'Opportunities', match: (p: string) => p.startsWith('/meet') },
    { href: '/watching', label: 'Watching', match: (p: string) => p.startsWith('/watching') },
  ];
</script>

<nav style="display:flex;gap:2px;flex-shrink:0">
  {#each items as it (it.href)}
    {@const on = it.match(route.path)}
    <a
      href={it.href}
      aria-current={on ? 'page' : undefined}
      style="font-size:{compact ? '11px' : '13px'};font-weight:{on ? 600 : 500};color:{on ? '#c4916a' : '#7a7268'};background:{on ? 'rgba(196,145,106,.09)' : 'transparent'};padding:{compact ? '4px 10px' : '6px 12px'};border-radius:7px;text-decoration:none;white-space:nowrap"
    >{it.label}</a>
  {/each}
</nav>
