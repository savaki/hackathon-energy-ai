<script lang="ts">
  import SiteImage from '../radar/SiteImage.svelte';
  import { soft } from '../radar/types';
  import { link } from '../router.svelte';
  import { fmtDay, fmtFull, fmtMonth, loadProjectDetail, type ProjectDetail } from './types';

  let { id }: { id: string } = $props();

  const hasMapsKey = !!import.meta.env.VITE_GOOGLE_MAPS_API_KEY;

  let data = $state<ProjectDetail | null>(null);
  let loadError = $state<string | null>(null);
  let whyOpen = $state(false);

  const banner = $derived(!!(data?.coordinate && hasMapsKey));

  $effect(() => {
    data = null;
    loadError = null;
    whyOpen = false;
    loadProjectDetail(id)
      .then((d) => (data = d))
      .catch((e) => (loadError = String(e)));
  });

  const timelineMeta = $derived(
    data && data.events.length
      ? `${data.events.length} events · ${new Set(data.events.map((e) => e.source.id)).size} systems · ${fmtMonth(data.events[0].occurredOn)} – ${fmtMonth(data.events[data.events.length - 1].occurredOn)}`
      : ''
  );

  function handleKeydown(e: KeyboardEvent) {
    if (e.key === 'Escape') whyOpen = false;
  }
</script>

<svelte:window onkeydown={handleKeydown} />

<div use:link style="height:100vh;overflow-y:auto;background:#f7f5f2">
  {#if loadError}
    <div style="padding:40px;font-family:'JetBrains Mono',monospace;font-size:12px;color:#c45a4a">
      failed to load project: {loadError} · <a href="/">back to radar</a>
    </div>
  {:else if data}
    <!-- app bar -->
    <div style="background:#fff;border-bottom:1px solid rgba(0,0,0,0.06);height:52px;display:flex;align-items:center;gap:12px;padding:0 28px;position:sticky;top:0;z-index:50">
      <div style="width:20px;height:20px;border-radius:6px;background:linear-gradient(135deg,#c4916a,#a87a58);flex-shrink:0"></div>
      <a href="/" style="font-size:15px;font-weight:600;letter-spacing:-0.01em;color:#2c2825;text-decoration:none">Candid</a>
      <div style="width:1px;height:18px;background:rgba(0,0,0,0.1);margin:0 4px"></div>
      <a href="/" style="font-size:13px;color:#7a7268;text-decoration:none">Origination</a>
      <span style="font-size:12px;color:#a39e96">/</span>
      <a href="/" style="font-size:13px;color:#7a7268;text-decoration:none">Projects</a>
      <span style="font-size:12px;color:#a39e96">/</span>
      <span style="font-size:13px;font-weight:500;white-space:nowrap;overflow:hidden;text-overflow:ellipsis">{data.name}</span>
      <div style="margin-left:auto;display:flex;align-items:center;gap:16px;flex-shrink:0">
        <a href="/meet" style="font-size:12px;font-weight:600;color:#a87a58;text-decoration:none">Who to meet →</a>
        <span style="display:flex;align-items:center;gap:8px">
          <span style="width:7px;height:7px;border-radius:50%;background:#4a9c6e;display:inline-block"></span>
          <span style="font-family:'JetBrains Mono',monospace;font-size:11px;color:#a39e96">sources refreshed {data.sourcesRefreshedAt}</span>
        </span>
      </div>
    </div>

    <!-- project header — site imagery as a hero banner when coordinates exist -->
    <div style="position:relative;background:{banner ? '#2c2825' : '#fff'};border-bottom:1px solid rgba(0,0,0,0.06)">
      {#if banner && data.coordinate}
        <div style="position:absolute;inset:0">
          <SiteImage
            coordinate={data.coordinate}
            name={data.name}
            height="100%"
            size="640x400"
            zoom={14}
            showBadge={false}
            scrim="linear-gradient(180deg, rgba(44,40,37,0.38) 0%, rgba(44,40,37,0.52) 60%, rgba(44,40,37,0.66) 100%)"
          />
        </div>
      {/if}
      <div style="position:relative;padding:{banner ? '96px 32px 22px' : '24px 32px 20px'}">
      <div style="display:flex;align-items:center;gap:14px;flex-wrap:wrap">
        <h1 style="margin:0;font-size:26px;font-weight:700;letter-spacing:-0.02em;color:{banner ? '#fff' : '#2c2825'};{banner ? 'text-shadow:0 1px 14px rgba(0,0,0,0.45)' : ''}">{data.name}</h1>
        <span style="display:inline-flex;align-items:center;gap:7px;background:{data.stage.color};color:#fff;font-size:12px;font-weight:600;letter-spacing:0.04em;padding:5px 14px;border-radius:999px">STAGE&nbsp;·&nbsp;{data.stage.shortLabel.toUpperCase()}</span>
        <span style="position:relative;display:inline-flex">
          <button
            onclick={() => (whyOpen = !whyOpen)}
            style="display:inline-flex;align-items:center;gap:6px;background:{banner ? 'rgba(247,245,242,0.92)' : 'rgba(74,156,110,0.08)'};border:1px solid rgba(74,156,110,0.25);color:#4a9c6e;font-family:'DM Sans',sans-serif;font-size:12px;font-weight:600;padding:5px 12px;border-radius:999px;cursor:pointer"
          >{data.confidenceLabel} <span style="font-weight:400;opacity:0.8;border-bottom:1px dotted #4a9c6e">why?</span></button>
          {#if whyOpen}
            <div style="position:absolute;top:36px;left:0;width:380px;background:#fff;border:1px solid rgba(0,0,0,0.1);border-radius:12px;box-shadow:0 8px 28px rgba(0,0,0,0.12);padding:16px 18px;z-index:40">
              <div style="font-size:12px;font-weight:600;text-transform:uppercase;letter-spacing:0.05em;color:#a39e96;margin-bottom:10px">Why {data.stage.shortLabel} · {data.confidenceLabel.replace(' confidence', '')}</div>
              <div style="display:flex;flex-direction:column;gap:10px">
                {#each data.stageEvidence as ev}
                  <div style="display:flex;gap:9px">
                    <span style="color:{ev.polarity === '+' ? '#4a9c6e' : '#c45a4a'};font-weight:700">{ev.polarity === '+' ? '+' : '−'}</span>
                    <div style="font-size:13px;line-height:1.45">
                      {#if ev.reference?.url}<a href={ev.reference.url} target="_blank" rel="noopener noreferrer">{ev.reference.label}</a>{:else if ev.reference}{ev.reference.label}{/if}
                      {#if ev.occurredOn}<span style="font-family:'JetBrains Mono',monospace;font-size:11px;color:#a39e96"> {fmtFull(ev.occurredOn)}</span>{/if}
                      {#if ev.reference || ev.occurredOn}<span>&nbsp;—&nbsp;</span>{/if}{ev.text}
                    </div>
                  </div>
                {/each}
              </div>
            </div>
          {/if}
        </span>
        <div style="margin-left:auto;display:flex;gap:8px">
          <button style="font-family:'DM Sans',sans-serif;font-size:13px;font-weight:500;padding:7px 14px;border-radius:8px;border:1px solid rgba(0,0,0,0.1);background:#fff;cursor:pointer">☆ Watch</button>
          <button style="font-family:'DM Sans',sans-serif;font-size:13px;font-weight:500;padding:7px 14px;border-radius:8px;border:1px solid #c4916a;background:#c4916a;color:#fff;cursor:pointer">Export brief</button>
        </div>
      </div>
      <div style="display:flex;gap:22px;margin-top:10px;font-size:14px;color:{banner ? 'rgba(255,255,255,0.92)' : '#7a7268'};flex-wrap:wrap;{banner ? 'text-shadow:0 1px 8px rgba(0,0,0,0.45)' : ''}">
        <span>{data.county} County, {data.state}</span>
        {#if data.capacityMW > 0}<span style="font-family:'JetBrains Mono',monospace;font-size:13px">{data.capacityMW.toLocaleString()} MW</span>{/if}
        <span>{data.techLabel}</span>
        {#if data.queueId}<span style="font-family:'JetBrains Mono',monospace;font-size:13px">{data.queueId}</span>{/if}
        {#if banner}<span style="margin-left:auto;font-family:'JetBrains Mono',monospace;font-size:9px;font-weight:600;letter-spacing:0.05em;align-self:center;background:rgba(44,40,37,0.55);border-radius:5px;padding:3px 8px">SITE IMAGERY · NEAR SITE</span>{/if}
      </div>
      <!-- entity resolution strip -->
      <div style="margin-top:16px;display:flex;align-items:center;gap:10px;background:#faf6f1;border:1px solid rgba(196,145,106,0.25);border-radius:10px;padding:10px 14px;flex-wrap:wrap">
        <span style="font-size:11px;font-weight:600;text-transform:uppercase;letter-spacing:0.06em;color:#a87a58;white-space:nowrap">One project, {['zero', 'one', 'two', 'three', 'four', 'five'][data.identities.length] ?? data.identities.length} name{data.identities.length === 1 ? '' : 's'}</span>
        <div style="display:flex;gap:8px;flex-wrap:wrap">
          {#each data.identities as ident}
            <span style="display:inline-flex;align-items:center;gap:7px;background:#fff;border:1px solid rgba(0,0,0,0.08);border-radius:7px;padding:4px 10px;font-size:12px">
              <span style="width:7px;height:7px;border-radius:50%;background:{ident.color}"></span>{ident.name}
              <span style="font-family:'JetBrains Mono',monospace;font-size:10px;color:#a39e96">{ident.systems}</span>
            </span>
          {/each}
        </div>
        {#if data.matchSignals.length}
          <span style="margin-left:auto;font-size:12px;color:#7a7268" title={data.matchSignals.join(' · ')}>Matched on: {data.matchSignals.join(' · ')}</span>
        {/if}
      </div>
      </div>
    </div>

    <!-- body: timeline + rail -->
    <div style="display:grid;grid-template-columns:minmax(0,1fr) 372px;gap:28px;padding:28px 32px 44px;max-width:1440px;margin:0 auto">
      <!-- timeline spine -->
      <div>
        <div style="display:flex;align-items:baseline;gap:10px;margin-bottom:18px">
          <h2 style="margin:0;font-size:15px;font-weight:600">Source record</h2>
          <span style="font-family:'JetBrains Mono',monospace;font-size:11px;color:#a39e96">{timelineMeta}</span>
        </div>
        <div style="display:flex;flex-direction:column">
          {#each data.events as e, i (e.id)}
            {@const day = fmtDay(e.occurredOn)}
            <div style="display:flex;gap:0">
              <div style="width:96px;text-align:right;padding-top:16px;font-family:'JetBrains Mono',monospace;font-size:11px;color:#a39e96;line-height:1.4;flex-shrink:0">{day.top}<br>{day.bottom}</div>
              <div style="width:44px;display:flex;flex-direction:column;align-items:center;flex-shrink:0">
                {#if i > 0}<div style="width:2px;height:18px;background:rgba(0,0,0,0.08);flex-shrink:0"></div>{/if}
                <div style="width:11px;height:11px;border-radius:50%;background:{e.source.color};box-shadow:0 0 0 3px {soft(e.source.color, 0.15)};{i === 0 ? 'margin-top:18px;' : ''}flex-shrink:0"></div>
                {#if i < data.events.length - 1}<div style="width:2px;flex:1;background:rgba(0,0,0,0.08)"></div>{/if}
              </div>
              <div style="flex:1;min-width:0;background:#fff;border:1px solid rgba(0,0,0,0.06);border-radius:12px;padding:14px 18px;margin-bottom:{i < data.events.length - 1 ? '14px' : '0'};box-shadow:0 1px 3px rgba(0,0,0,0.04)">
                <div style="display:flex;align-items:center;gap:10px;flex-wrap:wrap">
                  <span style="font-family:'JetBrains Mono',monospace;font-size:10px;font-weight:600;letter-spacing:0.05em;color:{e.source.color};background:{soft(e.source.color, 0.08)};padding:2px 8px;border-radius:4px">{e.source.label}</span>
                  <span style="font-size:14px;font-weight:600">{e.title}</span>
                  {#if e.asAlias}
                    <span style="font-size:11px;color:#a87a58;background:rgba(196,145,106,0.1);padding:2px 8px;border-radius:4px">as {e.asAlias}</span>
                  {/if}
                  {#if e.triggeredStage}
                    <span style="font-size:11px;font-weight:600;color:#4a9c6e;background:rgba(74,156,110,0.08);padding:2px 8px;border-radius:4px">▲ triggered {e.triggeredStage}</span>
                  {/if}
                  {#if e.reference?.url}
                    <a href={e.reference.url} target="_blank" rel="noopener noreferrer" style="margin-left:auto;font-size:12px;font-weight:500;white-space:nowrap">{e.reference.label} ↗</a>
                  {/if}
                </div>
                <div style="font-size:13px;color:#7a7268;margin-top:6px;line-height:1.45">{e.summary}</div>
              </div>
            </div>
          {/each}
        </div>
      </div>
      <!-- right rail -->
      <div style="display:flex;flex-direction:column;gap:20px">
        <div style="background:#fff;border:1px solid rgba(0,0,0,0.06);border-radius:12px;box-shadow:0 1px 3px rgba(0,0,0,0.04)">
          <div style="padding:14px 18px 10px;font-size:13px;font-weight:600">Key facts</div>
          {#each data.keyFacts as f}
            <div style="border-top:1px solid rgba(0,0,0,0.06);padding:11px 18px;display:flex;flex-direction:column;gap:3px">
              <div style="display:flex;justify-content:space-between;align-items:baseline">
                <span style="font-size:12px;color:#a39e96">{f.label}</span>
                {#if f.provenance === 'STATED'}
                  <span style="font-size:10px;font-weight:600;color:#4a9c6e;background:rgba(74,156,110,0.08);padding:1px 7px;border-radius:4px">STATED</span>
                {:else}
                  <span style="font-size:10px;font-weight:600;color:#c4916a;background:rgba(196,145,106,0.1);padding:1px 7px;border-radius:4px">INFERRED{f.confidence ? ` · ${f.confidence}` : ''}</span>
                {/if}
              </div>
              <div style="font-size:13px;font-weight:500">{f.value}{#if f.note}<span style="color:#7a7268;font-weight:400">&nbsp;({f.note})</span>{/if}</div>
              {#if f.citation}
                {#if f.citation.url}
                  <a href={f.citation.url} target="_blank" rel="noopener noreferrer" style="font-size:11px">{f.citation.label}</a>
                {:else}
                  <span style="font-size:11px;color:#a87a58">{f.citation.label}</span>
                {/if}
              {/if}
            </div>
          {/each}
        </div>
        <div style="background:#fff;border:1px solid rgba(0,0,0,0.06);border-radius:12px;box-shadow:0 1px 3px rgba(0,0,0,0.04)">
          <div style="padding:14px 18px 10px;font-size:13px;font-weight:600">Stage history</div>
          {#each data.stageHistory as t}
            <div style="border-top:1px solid rgba(0,0,0,0.06);padding:12px 18px;display:flex;gap:10px;{t.isCurrent ? 'background:rgba(196,145,106,0.05)' : ''}">
              <span style="font-family:'JetBrains Mono',monospace;font-size:11px;color:#a39e96;width:64px;flex-shrink:0">{fmtMonth(t.occurredOn)}</span>
              <div>
                <div style="font-size:13px;font-weight:{t.isCurrent ? 600 : 500}">
                  {t.fromStage} → {t.toStage}
                  {#if t.isCurrent}<span style="font-size:10px;font-weight:600;color:#4a9c6e;background:rgba(74,156,110,0.08);padding:1px 7px;border-radius:4px;margin-left:4px">CURRENT</span>{/if}
                </div>
                <div style="font-size:12px;color:#7a7268">Trigger: {t.trigger}</div>
              </div>
            </div>
          {/each}
        </div>
        <div style="display:flex;align-items:center;gap:8px;padding:0 4px">
          <span style="font-size:10.5px;color:#7a7268;flex-shrink:0">Stage confidence</span>
          <div style="flex:1;height:5px;border-radius:3px;background:rgba(0,0,0,0.05);overflow:hidden"><div style="height:100%;border-radius:3px;background:#4a9c6e;width:{Math.round(data.stageConfidence * 100)}%"></div></div>
          <span style="font-family:'JetBrains Mono',monospace;font-size:10.5px;font-weight:600;color:#4a9c6e">{Math.round(data.stageConfidence * 100)}%</span>
        </div>
      </div>
    </div>
  {:else}
    <div style="padding:40px;font-family:'JetBrains Mono',monospace;font-size:12px;color:#a39e96">loading…</div>
  {/if}
</div>
