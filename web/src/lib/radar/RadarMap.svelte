<script lang="ts">
  import { onMount } from 'svelte';
  import mapboxgl from 'mapbox-gl';
  import 'mapbox-gl/dist/mapbox-gl.css';
  import type { Project, RadarPage } from './types';

  let {
    page,
    stageFilter,
    lensTypeIds,
    queryIds,
    onselect,
    onzoom,
  }: {
    page: RadarPage;
    stageFilter: string | null;
    lensTypeIds: string[] | null;
    queryIds: string[] | null;
    onselect: (p: Project) => void;
    onzoom: (z: number) => void;
  } = $props();

  let container: HTMLDivElement;
  let map: mapboxgl.Map | undefined;
  let loaded = $state(false);

  export function flyTo(center: [number, number], zoom: number) {
    map?.flyTo({ center, zoom, duration: 900 });
  }

  onMount(() => {
    mapboxgl.accessToken = import.meta.env.VITE_MAPBOX_TOKEN ?? '';
    map = new mapboxgl.Map({
      container,
      style: page.map.styleUrl,
      center: [page.map.center.longitude, page.map.center.latitude],
      zoom: page.map.zoom,
      pitch: page.map.pitch,
      attributionControl: false,
    });
    map.addControl(new mapboxgl.AttributionControl({ compact: true }));
    map.addControl(new mapboxgl.NavigationControl({ showCompass: false }), 'bottom-right');
    map.on('zoom', () => onzoom(map!.getZoom()));
    map.on('load', () => {
      addBoundaries();
      addProjects();
      loaded = true;
    });
    return () => map?.remove();
  });

  async function addBoundaries() {
    if (!map) return;
    try {
      const res = await fetch('https://raw.githubusercontent.com/plotly/datasets/master/geojson-counties-fips.json');
      const gj = await res.json();
      const tx = { type: 'FeatureCollection', features: gj.features.filter((f: any) => String(f.id).startsWith('48')) };
      map.addSource('tx-counties', { type: 'geojson', data: tx as any });
      map.addLayer({
        id: 'tx-county-lines',
        type: 'line',
        source: 'tx-counties',
        paint: { 'line-color': 'rgba(168,122,88,0.13)', 'line-width': 0.6 },
      });
    } catch (e) {
      console.warn('counties failed', e);
    }
    let zipsLoading = false;
    map.on('zoomend', async () => {
      if (!map || map.getZoom() < 8.2 || zipsLoading) return;
      zipsLoading = true;
      try {
        const res = await fetch('https://raw.githubusercontent.com/OpenDataDE/State-zip-code-GeoJSON/master/tx_texas_zip_codes_geo.min.json');
        const gj = await res.json();
        map.addSource('tx-zips', { type: 'geojson', data: gj });
        map.addLayer({
          id: 'tx-zip-lines',
          type: 'line',
          source: 'tx-zips',
          minzoom: 8,
          paint: { 'line-color': 'rgba(82,137,160,0.35)', 'line-width': 0.6, 'line-dasharray': [2, 2] },
        });
        map.addLayer({
          id: 'tx-zip-labels',
          type: 'symbol',
          source: 'tx-zips',
          minzoom: 9,
          layout: { 'text-field': ['get', 'ZCTA5CE10'], 'text-size': 10, 'text-font': ['DIN Pro Medium', 'Arial Unicode MS Regular'] },
          paint: { 'text-color': 'rgba(82,137,160,0.75)', 'text-halo-color': '#fff', 'text-halo-width': 1 },
        });
      } catch (e) {
        console.warn('zips failed', e);
        zipsLoading = false;
      }
    });
  }

  function addProjects() {
    if (!map) return;
    const maxMW = Math.max(1200, ...page.projects.map((p) => p.capacityMW));
    map.addSource('projects', {
      type: 'geojson',
      data: {
        type: 'FeatureCollection',
        features: page.projects.map((p) => ({
          type: 'Feature',
          geometry: { type: 'Point', coordinates: [p.location.coordinate.longitude, p.location.coordinate.latitude] },
          properties: {
            id: p.id,
            ptype: p.projectType.id,
            stage: p.stage.id,
            color: p.stage.color,
            r: Math.round(5.5 + (p.capacityMW / maxMW) * 10),
          },
        })),
      } as any,
    });
    map.addLayer({
      id: 'project-dots',
      type: 'circle',
      source: 'projects',
      paint: {
        'circle-color': ['get', 'color'],
        'circle-radius': ['get', 'r'],
        'circle-stroke-color': '#ffffff',
        'circle-stroke-width': 2,
        'circle-opacity': 0.95,
      },
    });
    map.on('click', 'project-dots', (e) => {
      const id = (e.features?.[0] as any)?.properties?.id;
      const p = page.projects.find((x) => x.id === id);
      if (p) onselect(p);
    });
    map.on('mouseenter', 'project-dots', () => (map!.getCanvas().style.cursor = 'pointer'));
    map.on('mouseleave', 'project-dots', () => (map!.getCanvas().style.cursor = ''));
  }

  $effect(() => {
    if (!map || !loaded || !map.getLayer('project-dots')) return;
    const conditions: any[] = [];
    if (lensTypeIds && lensTypeIds.length) conditions.push(['in', ['get', 'ptype'], ['literal', lensTypeIds]]);
    if (stageFilter !== null) conditions.push(['==', ['get', 'stage'], stageFilter]);
    if (queryIds !== null) conditions.push(['in', ['get', 'id'], ['literal', queryIds]]);
    map.setFilter('project-dots', conditions.length > 1 ? (['all', ...conditions] as any) : conditions[0] ?? null);
  });
</script>

<div bind:this={container} style="position:absolute;top:68px;left:0;right:0;bottom:0"></div>
