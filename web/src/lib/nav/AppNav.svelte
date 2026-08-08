<script lang="ts">
  import type { Snippet } from 'svelte';
  import NavLinks from './NavLinks.svelte';

  // Shared app bar for all non-map pages. `crumb` renders after the nav
  // (breadcrumb tail), `right` renders right-aligned (live pills, status).
  let { crumb, right }: { crumb?: Snippet; right?: Snippet } = $props();
</script>

<div style="height:52px;background:#fff;border-bottom:1px solid rgba(0,0,0,.06);display:flex;align-items:center;gap:12px;padding:0 24px;position:sticky;top:0;z-index:50">
  <div style="width:22px;height:22px;border-radius:6px;background:linear-gradient(135deg,#c4916a,#a87a58);flex-shrink:0"></div>
  <a href="/" style="font-size:15px;font-weight:600;letter-spacing:-.01em;color:#2c2825;text-decoration:none;flex-shrink:0">Candid</a>
  <div style="width:1px;height:18px;background:rgba(0,0,0,.1);margin:0 4px;flex-shrink:0"></div>
  <NavLinks />
  {#if crumb}
    <div style="display:flex;align-items:center;gap:10px;min-width:0">{@render crumb()}</div>
  {/if}
  <div style="margin-left:auto;display:flex;align-items:center;gap:12px;flex-shrink:0">
    {#if right}{@render right()}{/if}
  </div>
</div>
