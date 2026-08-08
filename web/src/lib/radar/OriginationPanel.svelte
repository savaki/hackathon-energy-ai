<script lang="ts">
  import { soft, type Stage } from './types';
  import type { OriginationData } from './origination';

  let {
    data,
    open,
    stages,
    onclose,
  }: {
    data: OriginationData | null;
    open: boolean;
    stages: Stage[];
    onclose: () => void;
  } = $props();

  const linkKeys = [
    'observation_to_project',
    'project_to_company',
    'cross_source_merges',
    'ferc_ownership_edges_kept',
    'speaker_to_company',
    'speaker_to_session',
  ];
  const sourceCount = $derived(
    data ? linkKeys.filter((k) => (data.census[k] ?? 0) > 0).length : 0
  );

  const short = (n: number) =>
    n >= 100000
      ? `${Math.round(n / 1000)}k`
      : n >= 1000
        ? `${(n / 1000).toFixed(1).replace(/\.0$/, '')}k`
        : `${n}`;

  const scoreColor = (s: number) => (s >= 80 ? '#4a9c6e' : s >= 60 ? '#d4a057' : '#a39e96');

  const stageOf = (id: string) => stages.find((s) => s.id === id) ?? null;
  const stageLabel = (id: string) => (stageOf(id)?.shortLabel ?? id).toUpperCase();
  const stageColor = (id: string) => stageOf(id)?.color ?? '#7a7268';

  function eventDate(iso: string): string | null {
    const d = new Date(iso);
    if (isNaN(d.getTime()) || d.getUTCFullYear() < 1971) return null;
    return d.toLocaleDateString('en-US', {
      month: 'short',
      day: 'numeric',
      year: 'numeric',
      timeZone: 'UTC',
    });
  }

  const ranked = $derived(
    data
      ? data.events.map((e) => ({
          ...e,
          opportunities: [...e.opportunities].sort((a, b) => b.score - a.score),
        }))
      : []
  );
</script>

<div
  role="complementary"
  aria-label="Origination opportunities"
  style="position:absolute;top:0;left:0;bottom:0;width:440px;max-width:92vw;z-index:40;background:rgba(255,255,255,0.97);backdrop-filter:blur(10px);border-right:1px solid rgba(0,0,0,0.08);box-shadow:8px 0 32px rgba(0,0,0,0.08);transform:{open ? 'translateX(0)' : 'translateX(-105%)'};transition:transform 0.32s cubic-bezier(0.32,0.72,0.28,1);display:flex;flex-direction:column"
>
  <div style="padding:18px 22px 14px;border-bottom:1px solid rgba(0,0,0,0.06)">
    <div style="display:flex;align-items:flex-start;gap:10px">
      <div style="flex:1">
        <div style="font-size:17px;font-weight:700;letter-spacing:-0.01em;line-height:1.2">Best conversation now</div>
        <div style="font-size:11px;color:#7a7268;margin-top:3px">Speakers with live early-stage projects, ranked per conference</div>
      </div>
      <button onclick={onclose} aria-label="Close origination panel" style="width:26px;height:26px;border-radius:7px;border:1px solid rgba(0,0,0,0.08);background:#fff;color:#7a7268;cursor:pointer;font-size:14px;line-height:1;flex-shrink:0">×</button>
    </div>
    {#if data}
      <div style="margin-top:12px">
        <div>
          <span style="font-family:'JetBrains Mono',monospace;font-size:14px;font-weight:600">{data.census.total.toLocaleString()}</span>
          <span style="font-size:10px;color:#7a7268;margin-left:4px">connections</span>
          <span style="font-family:'JetBrains Mono',monospace;font-size:14px;font-weight:600;margin-left:12px">{sourceCount}</span>
          <span style="font-size:10px;color:#7a7268;margin-left:4px">sources</span>
        </div>
        <div style="font-family:'JetBrains Mono',monospace;font-size:9px;color:#a39e96;margin-top:5px">{short(data.census.observation_to_project)} obs→project · {short(data.census.project_to_company)} project→company · {short(data.census.ferc_ownership_edges_kept)} ownership · {short(data.census.speaker_to_company)} speakers</div>
      </div>
    {/if}
  </div>

  <div style="flex:1;overflow-y:auto;padding:14px 22px 24px">
    {#if data}
      {#each ranked as event (event.slug)}
        <div style="margin-bottom:20px">
          <div style="display:flex;align-items:baseline;gap:8px;padding-bottom:7px;border-bottom:1px solid rgba(0,0,0,0.06);margin-bottom:9px">
            <span style="font-size:13px;font-weight:700;letter-spacing:-0.01em">{event.name}</span>
            {#if eventDate(event.starts_at)}
              <span style="font-family:'JetBrains Mono',monospace;font-size:9px;color:#a39e96">{eventDate(event.starts_at)}</span>
            {/if}
            <span style="font-family:'JetBrains Mono',monospace;font-size:9px;color:#a39e96;margin-left:auto">{event.opportunities.length} warm</span>
          </div>
          {#each event.opportunities as opp, i (opp.speaker_id + opp.project_id)}
            {@const sc = stageColor(opp.stage)}
            <div style="background:#fff;border:1px solid {i === 0 ? 'rgba(196,145,106,0.35)' : 'rgba(0,0,0,0.06)'};border-radius:12px;padding:12px 14px;margin-bottom:8px;box-shadow:0 1px 3px rgba(0,0,0,0.04);display:flex;gap:12px;align-items:flex-start">
              <div style="flex:1;min-width:0">
                <div style="font-size:13.5px;font-weight:700;color:#2c2825;line-height:1.25">{opp.speaker_name}</div>
                <div style="font-size:11.5px;color:#7a7268;margin-top:2px">{opp.title} · {opp.company}</div>
                {#if opp.session}
                  <div style="font-size:11px;color:#a39e96;margin-top:3px">🗓 {opp.session}</div>
                {/if}
                <div style="display:flex;align-items:center;gap:7px;flex-wrap:wrap;margin-top:8px">
                  <span style="font-size:12px;font-weight:600;color:#2c2825">{opp.project_name}</span>
                  <span style="font-family:'JetBrains Mono',monospace;font-size:9px;font-weight:600;letter-spacing:0.04em;color:{sc};background:{soft(sc, 0.13)};padding:2px 8px;border-radius:4px">{stageLabel(opp.stage)}</span>
                  {#if opp.capacity_mw > 0}
                    <span style="font-family:'JetBrains Mono',monospace;font-size:10.5px;color:#7a7268">{opp.capacity_mw.toLocaleString()} MW</span>
                  {/if}
                  {#if opp.county}
                    <span style="font-family:'JetBrains Mono',monospace;font-size:10.5px;color:#7a7268">{opp.county} County</span>
                  {/if}
                </div>
                {#if opp.reason}
                  <div style="font-size:11.5px;font-style:italic;color:#7a7268;line-height:1.45;margin-top:6px">{opp.reason}</div>
                {/if}
              </div>
              <span style="font-family:'JetBrains Mono',monospace;font-size:11px;font-weight:600;color:#fff;background:{scoreColor(opp.score)};border-radius:6px;padding:3px 8px;flex-shrink:0">{opp.score}</span>
            </div>
          {/each}
        </div>
      {/each}
    {:else}
      <div style="font-family:'JetBrains Mono',monospace;font-size:11px;color:#a39e96;padding:20px 0">loading opportunities…</div>
    {/if}
  </div>
</div>
