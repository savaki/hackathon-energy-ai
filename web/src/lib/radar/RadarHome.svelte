<script lang="ts">
  import RadarMap from './RadarMap.svelte';
  import SiteImage from './SiteImage.svelte';
  import OriginationPanel from './OriginationPanel.svelte';
  import { loadRadarPage, soft, type Project, type RadarPage } from './types';
  import { loadOrigination, type OriginationData } from './origination';
  import { link } from '../router.svelte';
  import NavLinks from '../nav/NavLinks.svelte';
  import CorpusBadge from '../corpus/CorpusBadge.svelte';

  let data = $state<RadarPage | null>(null);
  let origination = $state<OriginationData | null>(null);
  let originationOpen = $state(false);
  let loadError = $state<string | null>(null);
  let lensId = $state('all');
  let stageFilter = $state<string | null>(null);
  let nameQuery = $state('');
  let newOnly = $state(false);
  let selected = $state<Project | null>(null);
  let panelOpen = $state(false);
  let zoom = $state(5.35);
  let mapComponent = $state<RadarMap>();

  loadRadarPage()
    .then((d) => {
      data = d;
      lensId = d.page.defaultLensId;
    })
    .catch((e) => (loadError = String(e)));

  loadOrigination()
    .then((d) => (origination = d))
    .catch(() => {});

  const originationCount = $derived(
    origination ? origination.events.reduce((s, e) => s + e.opportunities.length, 0) : 0
  );
  const lens = $derived(data?.lenses.find((l) => l.id === lensId) ?? null);
  const lensTypeIds = $derived(lens && lens.projectTypeIds.length ? lens.projectTypeIds : null);
  const lensProjects = $derived(
    data ? data.projects.filter((p) => !lensTypeIds || lensTypeIds.includes(p.projectType.id)) : []
  );
  const query = $derived(nameQuery.trim().toLowerCase());
  const matchesQuery = (p: Project) =>
    !query ||
    p.name.toLowerCase().includes(query) ||
    p.aliases.some((a) => a.toLowerCase().includes(query));
  const queryProjects = $derived(
    lensProjects.filter((p) => matchesQuery(p) && (!newOnly || p.isNew))
  );
  const queryIds = $derived(query || newOnly ? queryProjects.map((p) => p.id) : null);
  const visible = $derived(
    stageFilter === null ? queryProjects : queryProjects.filter((p) => p.stage.id === stageFilter)
  );
  const statGW = $derived((visible.reduce((s, p) => s + p.capacityMW, 0) / 1000).toFixed(1));
  const statEarly = $derived(visible.filter((p) => p.stage.order <= 2).length);
  const statNew = $derived(visible.filter((p) => p.isNew).length);
  const panelExpanded = $derived(stageFilter !== null || query !== '');
  const listProjects = $derived(
    panelExpanded
      ? queryProjects
          .filter((p) => stageFilter === null || p.stage.id === stageFilter)
          .sort((a, b) => b.capacityMW - a.capacityMW)
      : []
  );
  const matchedAlias = (p: Project) =>
    query && !p.name.toLowerCase().includes(query)
      ? (p.aliases.find((a) => a.toLowerCase().includes(query)) ?? null)
      : null;
  const selectedStage = $derived(data?.stages.find((s) => s.id === stageFilter) ?? null);
  const pipelineStages = $derived(
    data
      ? data.stages.map((stage) => {
          const projects = queryProjects.filter((p) => p.stage.id === stage.id);
          const isSel = stageFilter === stage.id;
          return {
            stage,
            count: projects.length,
            hasNew: projects.some((p) => p.isNew),
            flex: Math.max(projects.length, 0.45),
            bg: soft(stage.color, isSel ? 0.2 : 0.09),
            border: isSel ? stage.color : soft(stage.color, 0.22),
            shadow: isSel ? `0 0 0 1px ${stage.color}` : 'none',
            opacity: !projects.length ? 0.4 : stageFilter !== null && !isSel ? 0.5 : 1,
          };
        })
      : []
  );

  function setLens(id: string) {
    lensId = id;
    stageFilter = null;
    panelOpen = false;
  }
  function setStage(id: string, count: number) {
    if (!count) return;
    stageFilter = stageFilter === id ? null : id;
    panelOpen = false;
  }
  function selectProject(p: Project) {
    selected = p;
    panelOpen = true;
    mapComponent?.flyTo(
      [p.location.coordinate.longitude + 0.6, p.location.coordinate.latitude],
      Math.max(zoom, 7)
    );
  }
  function handleKeydown(e: KeyboardEvent) {
    if (e.key === 'Escape' && originationOpen) {
      e.preventDefault();
      originationOpen = false;
    } else if (e.key === 'Escape' && panelOpen) {
      e.preventDefault();
      panelOpen = false;
    }
  }

  const mwLabel = (mw: number) => (mw > 0 ? mw.toLocaleString() : '—');
</script>

<svelte:window onkeydown={handleKeydown} />

{#if loadError}
  <div style="padding:40px;font-family:'JetBrains Mono',monospace;font-size:12px;color:#c45a4a">
    failed to load page data: {loadError}
  </div>
{:else if data}
  <div use:link style="position:relative;width:100vw;height:100vh;overflow:hidden;background:#f7f5f2">
    <RadarMap
      bind:this={mapComponent}
      page={data}
      {stageFilter}
      {lensTypeIds}
      {queryIds}
      onselect={selectProject}
      onzoom={(z) => (zoom = z)}
    />

    <header style="position:absolute;top:0;left:0;right:0;height:68px;z-index:30;background:rgba(255,255,255,.98);border-bottom:1px solid rgba(0,0,0,.07);box-shadow:0 1px 8px rgba(0,0,0,.04);display:flex;align-items:center;gap:22px;padding:0 18px;overflow-x:auto">
      <div style="display:flex;align-items:center;gap:10px;flex-shrink:0">
        <div style="width:30px;height:30px;border-radius:9px;background:linear-gradient(135deg,#c4916a,#a87a58);display:flex;align-items:center;justify-content:center">
          <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="#fff" stroke-width="2" stroke-linecap="round"><circle cx="12" cy="12" r="2"></circle><path d="M16.24 7.76a6 6 0 010 8.49"></path><path d="M19.07 4.93a10 10 0 010 14.14"></path></svg>
        </div>
        <div>
          <div style="font-size:15px;font-weight:700;line-height:1.1">{data.page.title}</div>
          <div style="font-family:'JetBrains Mono',monospace;font-size:8.5px;color:#a39e96;margin-top:3px">{data.page.subtitle}</div>
        </div>
      </div>
      <div style="width:1px;height:28px;background:rgba(0,0,0,.08);flex-shrink:0"></div>
      <nav style="display:flex;gap:5px;flex-shrink:0">
        {#each data.lenses as l (l.id)}
          {@const on = l.id === lensId}
          <button
            onclick={() => setLens(l.id)}
            style="font-family:'DM Sans',sans-serif;font-size:11px;font-weight:{on ? 600 : 400};padding:5px 11px;border-radius:8px;border:1px solid {on ? 'rgba(196,145,106,0.4)' : 'rgba(0,0,0,0.1)'};background:{on ? 'rgba(196,145,106,0.1)' : '#fff'};color:{on ? '#a87a58' : '#7a7268'};cursor:pointer;white-space:nowrap"
          >{l.label}</button>
        {/each}
        <button
          onclick={() => (originationOpen = !originationOpen)}
          aria-pressed={originationOpen}
          style="display:flex;align-items:center;gap:6px;font-family:'DM Sans',sans-serif;font-size:11px;font-weight:600;padding:5px 11px;border-radius:8px;border:1px solid #c4916a;background:{originationOpen ? 'rgba(196,145,106,0.14)' : '#fff'};color:#a87a58;cursor:pointer;white-space:nowrap"
        >
          Origination
          {#if origination}
            <span style="font-family:'JetBrains Mono',monospace;font-size:9px;font-weight:600;color:#fff;background:#c4916a;border-radius:8px;padding:1px 6px">{originationCount}</span>
          {/if}
        </button>
      </nav>
      <div style="width:1px;height:28px;background:rgba(0,0,0,.08);flex-shrink:0"></div>
      <NavLinks compact />
      <div style="display:flex;align-items:center;gap:22px;margin-left:auto;flex-shrink:0">
        <CorpusBadge />
        <div><span style="font-family:'JetBrains Mono',monospace;font-size:14px;font-weight:600">{visible.length}</span><span style="font-size:10px;color:#7a7268;margin-left:4px">projects</span></div>
        <div><span style="font-family:'JetBrains Mono',monospace;font-size:14px;font-weight:600">{statGW}</span><span style="font-size:10px;color:#7a7268;margin-left:4px">GW</span></div>
        <div><span style="font-family:'JetBrains Mono',monospace;font-size:14px;font-weight:600;color:#c4916a">{statEarly}</span><span style="font-size:10px;color:#7a7268;margin-left:4px">pre-FEED</span></div>
        <button
          onclick={() => (newOnly = !newOnly)}
          aria-pressed={newOnly}
          title="Show only new projects"
          style="display:flex;align-items:center;gap:6px;background:{newOnly ? 'rgba(74,156,110,.18)' : 'rgba(74,156,110,.09)'};border:1px solid {newOnly ? '#4a9c6e' : 'transparent'};border-radius:8px;padding:5px 9px;cursor:pointer"
        >
          <span style="width:6px;height:6px;border-radius:50%;background:#4a9c6e;animation:livedot 1.6s ease infinite"></span>
          <span style="font-family:'JetBrains Mono',monospace;font-size:9px;font-weight:600;color:#4a9c6e">{statNew} NEW</span>
        </button>
      </div>
    </header>

    <section style="position:absolute;bottom:16px;left:{panelOpen ? 'calc((100vw - min(400px,92vw)) / 2)' : '50%'};transform:translateX(-50%);z-index:10;width:{panelOpen ? 'calc(100vw - min(400px,92vw) - 32px)' : 'calc(100vw - 32px)'};height:{panelExpanded ? '40vh' : '104px'};background:rgba(255,255,255,.96);backdrop-filter:blur(10px);border:1px solid rgba(0,0,0,.07);border-radius:16px;box-shadow:0 4px 20px rgba(0,0,0,.1);padding:13px 14px 12px;transition:left .32s cubic-bezier(0.32,0.72,0.28,1),width .32s cubic-bezier(0.32,0.72,0.28,1),height .26s ease;display:flex;flex-direction:column">
      <div style="display:flex;align-items:center;gap:8px;flex-shrink:0">
        <span style="font-size:12px;font-weight:700;letter-spacing:-.01em">Projects by stage</span>
        <span style="font-family:'JetBrains Mono',monospace;font-size:9px;color:#a39e96">{lensProjects.length} tracked</span>
        <span style="font-size:9.5px;color:#a39e96;margin-left:auto">Width reflects project count · select a stage</span>
      </div>
      <div style="display:flex;gap:5px;height:54px;margin-top:9px;flex-shrink:0">
        <div style="position:relative;flex-shrink:0;width:280px">
          <input
            type="text"
            bind:value={nameQuery}
            placeholder="Filter by name or LLC…"
            aria-label="Filter projects by name"
            onkeydown={(e) => {
              if (e.key === 'Escape' && nameQuery) {
                e.stopPropagation();
                nameQuery = '';
              }
            }}
            style="font-family:'DM Sans',sans-serif;font-size:14px;width:100%;height:100%;padding:0 32px 0 14px;border:1px solid {query ? 'rgba(196,145,106,0.5)' : 'rgba(0,0,0,0.12)'};border-radius:9px;background:{query ? 'rgba(196,145,106,0.06)' : '#fff'};color:#2c2825;outline:none;box-sizing:border-box"
          />
          {#if nameQuery}
            <button
              onclick={() => (nameQuery = '')}
              aria-label="Clear name filter"
              style="position:absolute;right:9px;top:50%;transform:translateY(-50%);border:0;background:transparent;color:#a39e96;font-size:16px;line-height:1;cursor:pointer;padding:2px"
            >×</button>
          {/if}
        </div>
        {#each pipelineStages as s (s.stage.id)}
          <button
            class="stage-bar"
            title="{s.stage.label}: {s.count} projects"
            aria-label="Show {s.stage.label} projects"
            onclick={() => setStage(s.stage.id, s.count)}
            style="flex:{s.flex} 1 0;min-width:70px;border:1px solid {s.border};border-radius:9px;background:{s.bg};box-shadow:{s.shadow};opacity:{s.opacity};padding:0 11px;color:#2c2825;display:flex;align-items:center;gap:7px;white-space:nowrap"
          >
            <span style="font-size:11px;font-weight:700;overflow:hidden;text-overflow:ellipsis">{s.stage.shortLabel}</span>
            <span style="display:{s.hasNew ? 'inline-block' : 'none'};width:7px;height:7px;border-radius:50%;background:#4a9c6e;flex-shrink:0"></span>
            <span style="font-family:'JetBrains Mono',monospace;font-size:12px;font-weight:600;color:{s.stage.color};margin-left:auto">{s.count}</span>
          </button>
        {/each}
      </div>
      {#if panelExpanded}
        <div style="display:flex;align-items:center;gap:7px;margin-top:11px;padding-top:9px;border-top:1px solid rgba(0,0,0,.07);flex-shrink:0">
          {#if selectedStage}
            <span style="width:8px;height:8px;border-radius:50%;background:{selectedStage.color}"></span>
            <span style="font-size:11px;font-weight:700">{selectedStage.label}</span>
            <span style="font-family:'JetBrains Mono',monospace;font-size:9px;color:#a39e96">{listProjects.length} projects on map{query ? ` · matching “${nameQuery.trim()}”` : ' · only this stage is listed'}</span>
            <button onclick={() => (stageFilter = null)} style="margin-left:auto;border:0;background:transparent;color:#7a7268;font-size:10px;cursor:pointer;padding:2px 0">Show all stages</button>
          {:else}
            <span style="font-size:11px;font-weight:700">Matches</span>
            <span style="font-family:'JetBrains Mono',monospace;font-size:9px;color:#a39e96">{listProjects.length} projects matching “{nameQuery.trim()}” · all stages</span>
            <button onclick={() => (nameQuery = '')} style="margin-left:auto;border:0;background:transparent;color:#7a7268;font-size:10px;cursor:pointer;padding:2px 0">Clear filter</button>
          {/if}
        </div>
        <div style="display:flex;flex-wrap:wrap;gap:7px;margin:5px -3px 0;padding:3px 3px 7px;align-content:flex-start;flex:1;min-height:0;overflow-y:auto;overflow-x:visible">
          {#each listProjects as p (p.id)}
            {@const pc = p.stage.color}
            <button
              class="pipeline-project"
              aria-label="Open {p.name}"
              onclick={() => selectProject(p)}
              title="{p.isNew ? 'NEW · ' : ''}{p.name} · {mwLabel(p.capacityMW)} MW · {p.stage.label} · updated {p.latestActivityAt}"
              style="flex:1 1 220px;max-width:330px;min-height:50px;padding:8px 10px;border:1px solid {soft(pc, 0.24)};border-radius:9px;background:{soft(pc, 0.09)};box-shadow:{selected?.id === p.id ? `0 0 0 2px ${pc}` : 'none'};display:flex;align-items:flex-start;gap:9px;color:#2c2825;text-align:left"
            >
              <span style="width:8px;height:8px;border-radius:50%;background:{pc};margin-top:4px;flex-shrink:0"></span>
              <span style="flex:1;min-width:0">
                <span style="display:block;font-family:'DM Sans',sans-serif;font-size:11px;font-weight:700;line-height:1.25;white-space:normal">{p.name}</span>
                <span style="display:block;font-family:'JetBrains Mono',monospace;font-size:8.5px;color:#7a7268;margin-top:3px;white-space:normal">{p.location.county} County · {mwLabel(p.capacityMW)} MW</span>
                {#if matchedAlias(p)}
                  <span style="display:block;font-family:'JetBrains Mono',monospace;font-size:8.5px;color:#5289a0;margin-top:2px;white-space:normal">aka {matchedAlias(p)}</span>
                {/if}
              </span>
              {#if !selectedStage}
                <span style="font-family:'JetBrains Mono',monospace;font-size:7.5px;font-weight:600;letter-spacing:0.04em;color:{pc};background:{soft(pc, 0.13)};border-radius:5px;padding:2px 5px;flex-shrink:0">{p.stage.shortLabel.toUpperCase()}</span>
              {/if}
              <span style="display:{p.isNew ? 'inline-block' : 'none'};font-family:'JetBrains Mono',monospace;font-size:7.5px;font-weight:700;color:#4a9c6e;background:rgba(74,156,110,.1);border-radius:5px;padding:2px 5px;flex-shrink:0">NEW</span>
            </button>
          {:else}
            <span style="font-family:'JetBrains Mono',monospace;font-size:10px;color:#a39e96;padding:12px 4px">no projects match</span>
          {/each}
        </div>
      {/if}
    </section>

    <div role="complementary" aria-label="Project details" style="position:absolute;top:68px;right:0;bottom:0;width:400px;max-width:92vw;z-index:20;background:rgba(255,255,255,0.97);backdrop-filter:blur(10px);border-left:1px solid rgba(0,0,0,0.08);box-shadow:-8px 0 32px rgba(0,0,0,0.08);transform:{panelOpen ? 'translateX(0)' : 'translateX(105%)'};transition:transform 0.32s cubic-bezier(0.32,0.72,0.28,1);display:flex;flex-direction:column">
      {#if selected}
        {@const sc = selected.stage.color}
        {#key selected.id}
          <SiteImage coordinate={selected.location.coordinate} name={selected.name} />
        {/key}
        <div style="padding:20px 22px 16px;border-bottom:1px solid rgba(0,0,0,0.06)">
          <div style="display:flex;align-items:flex-start;gap:10px">
            <div style="flex:1">
              <div style="font-size:19px;font-weight:700;letter-spacing:-0.01em;line-height:1.2">{selected.name}</div>
              <div style="font-size:12px;color:#7a7268;margin-top:3px">{selected.location.county} County · {selected.location.postalCode} · {selected.projectType.label}</div>
            </div>
            <button onclick={() => (panelOpen = false)} style="width:26px;height:26px;border-radius:7px;border:1px solid rgba(0,0,0,0.08);background:#fff;color:#7a7268;cursor:pointer;font-size:14px;line-height:1;flex-shrink:0">×</button>
          </div>
          <div style="display:flex;gap:6px;margin-top:10px;flex-wrap:wrap;align-items:center">
            <span style="font-family:'JetBrains Mono',monospace;font-size:10px;font-weight:600;padding:3px 9px;border-radius:5px;background:{soft(sc, 0.12)};color:{sc}">{selected.stage.label}</span>
            <span style="font-family:'JetBrains Mono',monospace;font-size:10px;padding:3px 9px;border-radius:5px;background:rgba(0,0,0,0.04);color:#7a7268">{mwLabel(selected.capacityMW)} MW</span>
            <a href="/radar/project/{selected.id}" style="margin-left:auto;font-size:11px;font-weight:600;color:#a87a58;text-decoration:none">Full story ↗</a>
          </div>
          <div style="margin-top:14px">
            <div style="display:flex;gap:3px">
              {#each data.stages as s (s.id)}
                <div style="flex:1;height:5px;border-radius:3px;background:{s.order <= selected.stage.order ? s.color : 'rgba(0,0,0,0.06)'}"></div>
              {/each}
            </div>
            <div style="display:flex;justify-content:space-between;margin-top:4px">
              <span style="font-family:'JetBrains Mono',monospace;font-size:8px;color:#a39e96">CONCEPT</span>
              <span style="font-family:'JetBrains Mono',monospace;font-size:8px;color:#a39e96">COD</span>
            </div>
          </div>
          <div style="display:flex;align-items:center;gap:8px;margin-top:12px">
            <span style="font-size:10.5px;color:#7a7268;flex-shrink:0">Stage confidence</span>
            <div style="flex:1;height:5px;border-radius:3px;background:rgba(0,0,0,0.05);overflow:hidden"><div style="height:100%;border-radius:3px;background:#4a9c6e;width:{Math.round(selected.stageConfidence * 100)}%"></div></div>
            <span style="font-family:'JetBrains Mono',monospace;font-size:10.5px;font-weight:600;color:#4a9c6e">{Math.round(selected.stageConfidence * 100)}%</span>
          </div>
        </div>
        <div style="padding:12px 22px;border-bottom:1px solid rgba(0,0,0,0.06);background:#faf6f1">
          <div style="font-size:10px;font-weight:600;text-transform:uppercase;letter-spacing:0.06em;color:#a39e96;margin-bottom:6px">Resolved entities</div>
          <div style="display:flex;gap:5px;flex-wrap:wrap">
            {#each selected.aliases as a (a)}
              <span style="font-family:'JetBrains Mono',monospace;font-size:10px;padding:3px 8px;border-radius:5px;background:rgba(82,137,160,0.08);color:#5289a0">{a}</span>
            {/each}
          </div>
        </div>
        <div style="flex:1;overflow-y:auto;padding:16px 22px 24px">
          <div style="font-size:10px;font-weight:600;text-transform:uppercase;letter-spacing:0.06em;color:#a39e96;margin-bottom:12px">Stitched timeline · {selected.events.length} filings</div>
          {#each selected.events as e (e.id)}
            <div style="display:flex;gap:12px;padding-bottom:18px;position:relative">
              <div style="display:flex;flex-direction:column;align-items:center;flex-shrink:0">
                <span style="width:9px;height:9px;border-radius:50%;background:{e.source.color};border:2px solid #fff;box-shadow:0 0 0 1px rgba(0,0,0,0.1);margin-top:4px"></span>
                <span style="width:1.5px;flex:1;background:rgba(0,0,0,0.07);margin-top:4px"></span>
              </div>
              <div style="flex:1;min-width:0">
                <div style="display:flex;align-items:center;gap:7px">
                  <span style="font-family:'JetBrains Mono',monospace;font-size:8.5px;font-weight:600;padding:1px 6px;border-radius:4px;background:{soft(e.source.color, 0.1)};color:{e.source.color}">{e.source.label}</span>
                  <span style="font-family:'JetBrains Mono',monospace;font-size:9.5px;color:#a39e96">{e.occurredOn}</span>
                  <span style="font-family:'JetBrains Mono',monospace;font-size:8.5px;color:#a39e96;margin-left:auto">conf {e.confidence.toFixed(2)}</span>
                </div>
                <div style="font-size:13px;font-weight:600;margin-top:4px">{e.title}</div>
                <div style="font-size:12px;color:#7a7268;line-height:1.45;margin-top:2px">{e.summary}</div>
                {#if e.reference?.url}
                  <a href={e.reference.url} target="_blank" rel="noopener noreferrer" style="display:inline-flex;align-items:center;gap:4px;margin-top:7px;font-family:'JetBrains Mono',monospace;font-size:9px;font-weight:600;text-decoration:none;color:#5289a0">{e.reference.label} <span aria-hidden="true">↗</span></a>
                {/if}
              </div>
            </div>
          {/each}
        </div>
      {/if}
    </div>

    <OriginationPanel
      data={origination}
      open={originationOpen}
      stages={data.stages}
      onclose={() => (originationOpen = false)}
    />

    {#if zoom >= 6.8 && zoom < 8.2}
      <div style="position:absolute;bottom:{panelExpanded ? 'calc(40vh + 32px)' : '120px'};left:50%;transform:translateX(-50%);z-index:10;background:rgba(44,40,37,0.85);color:#faf6f1;font-family:'JetBrains Mono',monospace;font-size:10px;padding:6px 14px;border-radius:8px;pointer-events:none">zoom in for ZIP boundaries</div>
    {/if}
  </div>
{/if}
