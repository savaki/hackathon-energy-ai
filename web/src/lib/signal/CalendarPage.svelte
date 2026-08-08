<script lang="ts">
  import AppNav from '../nav/AppNav.svelte';
  import SiteFooter from '../corpus/SiteFooter.svelte';
  import { link } from '../router.svelte';
  import { dateRange, daysUntil, loadCalendarPage, type CalendarEvent, type CalendarPage } from './types';

  let data = $state<CalendarPage | null>(null);
  let loadError = $state<string | null>(null);

  loadCalendarPage()
    .then((d) => (data = d))
    .catch((e) => (loadError = String(e)));

  const upcoming = $derived(
    data
      ? data.groups
          .flatMap((g) => g.events)
          .filter((e) => e.status === 'AGENDA_LIVE' || e.status === 'PARTIAL_PARSE').length
      : 0
  );
  const totalSpeakers = $derived(
    data ? data.groups.flatMap((g) => g.events).reduce((s, e) => s + e.speakerCount, 0) : 0
  );
  const totalFits = $derived(
    data ? data.groups.flatMap((g) => g.events).reduce((s, e) => s + e.icpFits, 0) : 0
  );

  const STATUS_STYLE: Record<CalendarEvent['status'], { label: string; color: string; bg: string }> = {
    AGENDA_LIVE: { label: 'AGENDA LIVE', color: '#4a9c6e', bg: 'rgba(74,156,110,0.1)' },
    PARTIAL_PARSE: { label: 'PARTIAL PARSE', color: '#b98a2e', bg: 'rgba(185,138,46,0.12)' },
    NOT_PUBLISHED: { label: 'AGENDA NOT PUBLISHED', color: '#a39e96', bg: 'rgba(0,0,0,0.05)' },
    CRAWL_BLOCKED: { label: 'CRAWL BLOCKED', color: '#c45a4a', bg: 'rgba(196,90,74,0.1)' },
    PAST: { label: 'ARCHIVED', color: '#a39e96', bg: 'rgba(0,0,0,0.05)' },
  };
  const heatColor = (e: CalendarEvent) =>
    e.heat.kind === 'none' ? '#d8d4ce' : e.heat.score >= 80 ? '#c4916a' : e.heat.score >= 60 ? '#cc9a5f' : '#d4a057';
</script>

<div use:link style="height:100vh;overflow-y:auto;background:#f7f5f2">
  <AppNav>
    {#snippet right()}
      {#if data}
        <span style="font-family:'JetBrains Mono',monospace;font-size:10px;color:#a39e96">{data.watchingLabel}</span>
      {/if}
      <span style="display:flex;align-items:center;gap:7px;background:rgba(74,156,110,.09);border-radius:8px;padding:5px 10px">
        <span style="width:6px;height:6px;border-radius:50%;background:#4a9c6e;animation:livedot 1.6s ease infinite"></span>
        <span style="font-family:'JetBrains Mono',monospace;font-size:9px;font-weight:600;color:#4a9c6e">LIVE</span>
      </span>
    {/snippet}
  </AppNav>

  {#if loadError}
    <div style="padding:40px;font-family:'JetBrains Mono',monospace;font-size:12px;color:#c45a4a">
      failed to load: {loadError} · <a href="/">back to radar</a>
    </div>
  {:else if data}
    <div style="padding:22px 28px 40px;max-width:1200px;margin:0 auto">
      <div style="display:flex;align-items:flex-start;gap:20px">
        <div>
          <div style="font-size:20px;font-weight:600;letter-spacing:-.02em;color:#2c2825">{data.title}</div>
          <div style="font-size:13px;color:#7a7268;margin-top:2px;max-width:640px">{data.subtitle}</div>
        </div>
        <div style="margin-left:auto;display:flex;gap:16px;flex-shrink:0">
          <div style="text-align:right"><div style="font-family:'JetBrains Mono',monospace;font-size:18px;font-weight:600;color:#2c2825">{upcoming}</div><div style="font-size:11px;color:#a39e96">agendas live</div></div>
          <div style="text-align:right"><div style="font-family:'JetBrains Mono',monospace;font-size:18px;font-weight:600;color:#2c2825">{totalSpeakers.toLocaleString()}</div><div style="font-size:11px;color:#a39e96">speakers parsed</div></div>
          <div style="text-align:right"><div style="font-family:'JetBrains Mono',monospace;font-size:18px;font-weight:600;color:#c4916a">{totalFits}</div><div style="font-size:11px;color:#a39e96">ICP fits</div></div>
        </div>
      </div>

      <div style="background:#fff;border:1px solid rgba(0,0,0,.07);border-radius:12px;overflow:hidden;box-shadow:0 1px 3px rgba(0,0,0,.04);margin-top:16px">
        {#each data.groups as g (g.id)}
          <div style="padding:8px 20px;background:rgba(196,145,106,.06);border-bottom:1px solid rgba(0,0,0,.05);font-family:'JetBrains Mono',monospace;font-size:10px;font-weight:600;letter-spacing:.05em;color:#a87a58">{g.label}</div>
          {#each g.events as e (e.id)}
            {@const st = STATUS_STYLE[e.status]}
            {@const range = dateRange(e.startsOn, e.endsOn)}
            {@const dOut = daysUntil(e.startsOn)}
            {@const dim = e.status === 'PAST' || e.heat.kind === 'none'}
            <div style="display:grid;grid-template-columns:74px minmax(220px,1.2fr) 190px 150px 170px 96px;gap:16px;padding:14px 20px;border-bottom:1px solid rgba(0,0,0,.05);align-items:center;{dim ? 'opacity:.72;' : ''}">
              <!-- date block -->
              <div style="text-align:center;border:1px solid rgba(0,0,0,.08);border-radius:9px;padding:6px 4px;background:#faf6f1">
                <div style="font-family:'JetBrains Mono',monospace;font-size:9px;font-weight:600;letter-spacing:.06em;color:#a87a58">{range.month}</div>
                <div style="font-family:'JetBrains Mono',monospace;font-size:12px;font-weight:600;color:#2c2825;margin-top:1px">{range.days}</div>
              </div>
              <!-- event -->
              <div>
                <div style="font-size:14px;font-weight:600;color:#2c2825">{e.name}</div>
                <div style="font-size:11.5px;color:#7a7268;margin-top:1px">{e.organiser} · {e.city}</div>
                {#if e.note}<div style="font-size:11px;color:#a39e96;margin-top:2px">{e.note}</div>{/if}
              </div>
              <!-- status -->
              <div>
                <span style="font-family:'JetBrains Mono',monospace;font-size:9px;font-weight:600;letter-spacing:.04em;color:{st.color};background:{st.bg};padding:2px 8px;border-radius:4px">{st.label}</span>
                <div style="font-size:10.5px;color:#a39e96;margin-top:4px">{e.statusNote}</div>
              </div>
              <!-- counts -->
              <div style="font-size:11.5px;color:#7a7268;line-height:1.5">
                <span style="font-family:'JetBrains Mono',monospace;font-weight:600;color:#2c2825">{e.speakerCount.toLocaleString()}</span> speakers · <span style="font-family:'JetBrains Mono',monospace;font-weight:600;color:{e.icpFits > 0 ? '#4a9c6e' : '#a39e96'}">{e.icpFits}</span> ICP
                {#if e.priorEdition}<div style="font-size:10px;color:#a39e96">↺ {e.priorEdition}</div>{/if}
              </div>
              <!-- heat meter -->
              <div>
                <div style="display:flex;gap:3px">
                  {#each [0, 1, 2, 3, 4] as i (i)}
                    <span style="flex:1;height:7px;border-radius:3px;background:{e.heat.score > i * 20 ? heatColor(e) : 'rgba(0,0,0,0.07)'}"></span>
                  {/each}
                </div>
                <div style="font-family:'JetBrains Mono',monospace;font-size:9px;font-weight:600;letter-spacing:.04em;color:{e.heat.kind === 'none' ? '#a39e96' : '#a87a58'};margin-top:4px">
                  {e.heat.label}{e.heat.kind === 'projected' ? ` ~${e.heat.score}` : e.heat.kind === 'live' ? ` ${e.heat.score}` : ''}
                </div>
              </div>
              <!-- countdown / action -->
              <div style="text-align:right">
                {#if dOut !== null && dOut >= 0 && e.status !== 'PAST'}
                  <div style="font-family:'JetBrains Mono',monospace;font-size:13px;font-weight:600;color:{dOut <= 45 ? '#c4916a' : '#7a7268'}">T−{dOut}d</div>
                {/if}
                {#if e.meetLink}
                  <a href="/meet" style="font-size:11px;font-weight:600;color:#a87a58;text-decoration:none">matches →</a>
                {/if}
              </div>
            </div>
          {/each}
        {/each}
      </div>
      <div style="font-size:12px;color:#a39e96;margin-top:12px">
        Recurring events are seeded and re-crawled on schedule; agenda versions are detected by content hash. New-event discovery beyond the seed list is the next build.
      </div>
    </div>
    <SiteFooter />
  {:else}
    <div style="padding:40px;font-family:'JetBrains Mono',monospace;font-size:12px;color:#a39e96">loading…</div>
  {/if}
</div>
