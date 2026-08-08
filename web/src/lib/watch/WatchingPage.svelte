<script lang="ts">
  import AppNav from '../nav/AppNav.svelte';
  import SiteFooter from '../corpus/SiteFooter.svelte';
  import { loadRadarPage, type Project } from '../radar/types';
  import { link } from '../router.svelte';
  import { loadWatches, toggleWatch, watchList, type Watch } from './store.svelte';

  // The watch list stores only ids (plus a name for projects that later drop
  // out of the feed); everything else is joined from the radar payload.
  let projects = $state<Map<string, Project> | null>(null);
  let loadError = $state<string | null>(null);

  loadWatches(true);
  loadRadarPage()
    .then((page) => (projects = new Map(page.projects.map((p) => [p.id, p]))))
    .catch((e) => (loadError = String(e)));

  interface Row {
    watch: Watch;
    project: Project | null;
    movedSinceWatched: boolean;
  }

  const rows = $derived<Row[]>(
    watchList.items.map((watch) => {
      const project = projects?.get(watch.projectId) ?? null;
      return {
        watch,
        project,
        movedSinceWatched: !!project?.latestActivityAt && project.latestActivityAt > watch.createdAt,
      };
    })
  );
  const totalMW = $derived(rows.reduce((sum, r) => sum + (r.project?.capacityMW ?? 0), 0));
  const movedCount = $derived(rows.filter((r) => r.movedSinceWatched).length);
  const loading = $derived(!watchList.loaded || (!projects && !loadError));

  function fmtWatchedOn(iso: string): string {
    const d = new Date(iso);
    return Number.isNaN(d.getTime()) ? '—' : d.toISOString().slice(0, 10);
  }
</script>

<!-- The shell carries the footer's colour so a short list leaves dark space,
     not a light band, under the provenance footer. -->
<div use:link style="height:100vh;overflow-y:auto;background:#2c2825">
 <div style="background:#f7f5f2">
  <AppNav>
    {#snippet right()}
      <span style="font-family:'JetBrains Mono',monospace;font-size:10px;color:#a39e96">
        {watchList.items.length} watched
      </span>
    {/snippet}
  </AppNav>

  <div style="padding:22px 28px 40px;max-width:1200px;margin:0 auto">
    <div style="display:flex;align-items:flex-start;gap:20px">
      <div>
        <div style="font-size:20px;font-weight:600;letter-spacing:-.02em;color:#2c2825">Watching</div>
        <div style="font-size:13px;color:#7a7268;margin-top:2px;max-width:640px">
          Projects you starred. The list is kept per browser — no login — and re-checked against every pipeline run.
        </div>
      </div>
      {#if rows.length}
        <div style="margin-left:auto;display:flex;gap:16px;flex-shrink:0">
          <div style="text-align:right">
            <div style="font-family:'JetBrains Mono',monospace;font-size:18px;font-weight:600;color:#2c2825">{rows.length}</div>
            <div style="font-size:11px;color:#a39e96">projects</div>
          </div>
          <div style="text-align:right">
            <div style="font-family:'JetBrains Mono',monospace;font-size:18px;font-weight:600;color:#2c2825">{(totalMW / 1000).toFixed(1)}</div>
            <div style="font-size:11px;color:#a39e96">GW watched</div>
          </div>
          <div style="text-align:right">
            <div style="font-family:'JetBrains Mono',monospace;font-size:18px;font-weight:600;color:{movedCount ? '#c4916a' : '#a39e96'}">{movedCount}</div>
            <div style="font-size:11px;color:#a39e96">moved since</div>
          </div>
        </div>
      {/if}
    </div>

    {#if watchList.error}
      <div style="margin-top:16px;background:rgba(196,90,74,.08);border:1px solid rgba(196,90,74,.25);border-radius:10px;padding:12px 16px;font-size:12.5px;color:#c45a4a">
        Watch list unavailable: {watchList.error}
      </div>
    {/if}
    {#if loadError}
      <div style="margin-top:16px;font-family:'JetBrains Mono',monospace;font-size:12px;color:#c45a4a">
        failed to load project data: {loadError}
      </div>
    {/if}

    {#if loading}
      <div style="padding:40px 0;font-family:'JetBrains Mono',monospace;font-size:12px;color:#a39e96">loading…</div>
    {:else if !rows.length}
      <div style="margin-top:18px;background:#fff;border:1px solid rgba(0,0,0,.07);border-radius:12px;padding:44px 32px;text-align:center;box-shadow:0 1px 3px rgba(0,0,0,.04)">
        <div style="font-size:26px;color:#c4916a">☆</div>
        <div style="font-size:15px;font-weight:600;color:#2c2825;margin-top:8px">Nothing watched yet</div>
        <div style="font-size:13px;color:#7a7268;margin-top:4px;max-width:460px;margin-inline:auto">
          Open any project and hit Watch. Watched projects collect here so a new filing on one of them is the first thing you see.
        </div>
        <a href="/" style="display:inline-block;margin-top:16px;font-size:13px;font-weight:600;color:#a87a58;text-decoration:none">Browse the radar →</a>
      </div>
    {:else}
      <div style="background:#fff;border:1px solid rgba(0,0,0,.07);border-radius:12px;overflow:hidden;box-shadow:0 1px 3px rgba(0,0,0,.04);margin-top:16px">
        {#each rows as row (row.watch.projectId)}
          {@const p = row.project}
          <div style="display:grid;grid-template-columns:minmax(220px,1.4fr) 150px 130px 130px 120px 92px;gap:16px;padding:14px 20px;border-bottom:1px solid rgba(0,0,0,.05);align-items:center">
            <div style="min-width:0">
              <a
                href="/radar/project/{row.watch.projectId}"
                style="font-size:14px;font-weight:600;color:#2c2825;text-decoration:none"
              >{p?.name ?? row.watch.projectName ?? row.watch.projectId}</a>
              <div style="font-size:11.5px;color:#7a7268;margin-top:1px">
                {#if p}
                  {p.location.county} County, {p.location.state} · {p.projectType.label}
                {:else}
                  no longer in the current feed
                {/if}
              </div>
            </div>
            <div>
              {#if p}
                <span style="display:inline-block;background:{p.stage.color};color:#fff;font-size:10px;font-weight:600;letter-spacing:.04em;padding:3px 9px;border-radius:999px">{p.stage.shortLabel.toUpperCase()}</span>
              {/if}
            </div>
            <div style="font-family:'JetBrains Mono',monospace;font-size:12.5px;color:#2c2825">
              {p && p.capacityMW > 0 ? `${p.capacityMW.toLocaleString()} MW` : '—'}
            </div>
            <div style="font-size:11.5px;color:#7a7268">
              {#if p?.latestActivityAt}
                <span style="font-family:'JetBrains Mono',monospace">{p.latestActivityAt.slice(0, 10)}</span>
                <div style="font-size:10px;color:#a39e96">latest filing</div>
              {:else}
                —
              {/if}
            </div>
            <div>
              {#if row.movedSinceWatched}
                <span style="font-family:'JetBrains Mono',monospace;font-size:9px;font-weight:600;letter-spacing:.04em;color:#c4916a;background:rgba(196,145,106,.12);padding:2px 8px;border-radius:4px">NEW SINCE ★</span>
              {/if}
              <div style="font-size:10px;color:#a39e96;margin-top:{row.movedSinceWatched ? '4px' : '0'}">watched {fmtWatchedOn(row.watch.createdAt)}</div>
            </div>
            <div style="text-align:right">
              <button
                onclick={() => toggleWatch(row.watch.projectId, row.watch.projectName)}
                style="font-family:'DM Sans',sans-serif;font-size:12px;font-weight:500;color:#7a7268;background:transparent;border:1px solid rgba(0,0,0,.1);border-radius:7px;padding:5px 10px;cursor:pointer"
              >Unwatch</button>
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </div>
 </div>
 <SiteFooter />
</div>
