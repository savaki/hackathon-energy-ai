<script lang="ts">
  import type { Coordinate } from './types';

  let {
    coordinate,
    name,
    height = '130px',
    size = '400x160',
    zoom = 13,
    scrim = null,
    showBadge = true,
  }: {
    coordinate: Coordinate;
    name: string;
    height?: string;
    size?: string;
    zoom?: number;
    scrim?: string | null;
    showBadge?: boolean;
  } = $props();

  const key = import.meta.env.VITE_GOOGLE_MAPS_API_KEY ?? '';
  // Coordinates are often county-level approximations, so search a wide
  // radius for outdoor imagery and fall back to a satellite view of the area.
  const RADIUS_M = 5000;

  let kind = $state<'streetview' | 'satellite' | null>(null);

  const loc = $derived(`${coordinate.latitude},${coordinate.longitude}`);
  const imgUrl = $derived(
    kind === 'streetview'
      ? `https://maps.googleapis.com/maps/api/streetview?size=${size}&scale=2&location=${loc}&radius=${RADIUS_M}&source=outdoor&key=${key}`
      : `https://maps.googleapis.com/maps/api/staticmap?center=${loc}&zoom=${zoom}&size=${size}&scale=2&maptype=satellite&key=${key}`
  );

  $effect(() => {
    if (!key) return;
    kind = null;
    const metaLoc = loc;
    fetch(`https://maps.googleapis.com/maps/api/streetview/metadata?location=${metaLoc}&radius=${RADIUS_M}&source=outdoor&key=${key}`)
      .then((r) => r.json())
      .then((m) => {
        if (loc !== metaLoc) return;
        kind = m.status === 'OK' ? 'streetview' : 'satellite';
      })
      .catch(() => {
        if (loc === metaLoc) kind = 'satellite';
      });
  });
</script>

{#if key && kind}
  <div style="position:relative;height:{height};flex-shrink:0;overflow:hidden;border-bottom:1px solid rgba(0,0,0,0.06);background:#eceae6">
    <img
      src={imgUrl}
      alt="{kind === 'streetview' ? 'Street view' : 'Satellite view'} near {name}"
      style="width:100%;height:100%;object-fit:cover;display:block"
    />
    {#if scrim}
      <div style="position:absolute;inset:0;background:{scrim}"></div>
    {/if}
    {#if showBadge}
      <span style="position:absolute;left:10px;bottom:8px;font-family:'JetBrains Mono',monospace;font-size:8px;font-weight:600;letter-spacing:0.05em;color:#fff;background:rgba(44,40,37,0.72);border-radius:5px;padding:3px 7px">
        {kind === 'streetview' ? 'STREET VIEW · NEAR SITE' : 'SATELLITE · AREA VIEW'}
      </span>
    {/if}
  </div>
{/if}
