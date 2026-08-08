<script lang="ts">
  import { link } from '../router.svelte';
  import { daysOut, fmtMeetDate, loadMeetPage, type MeetPage, type MeetRow } from './types';

  let data = $state<MeetPage | null>(null);
  let loadError = $state<string | null>(null);

  // Facets: conference, minimum ICP, event window (days). null = off.
  let confFilter = $state<string | null>(null);
  let icpMin = $state<number | null>(70);
  let windowDays = $state<number | null>(180);

  loadMeetPage()
    .then((d) => (data = d))
    .catch((e) => (loadError = String(e)));

  function rowVisible(r: MeetRow): boolean {
    if (icpMin !== null && r.person.icpScore < icpMin) return false;
    if (windowDays !== null) {
      const d = daysOut(r.moment.date);
      if (d < 0 || d > windowDays) return false;
    }
    return true;
  }

  const groups = $derived(
    data
      ? data.groups
          .filter((g) => confFilter === null || g.conference === confFilter)
          .map((g) => ({ ...g, rows: g.rows.filter(rowVisible).sort((a, b) => b.score - a.score) }))
          .filter((g) => g.rows.length > 0)
      : []
  );
  const visibleRows = $derived(groups.flatMap((g) => g.rows));
  const next30 = $derived(visibleRows.filter((r) => {
    const d = daysOut(r.moment.date);
    return d >= 0 && d <= 30;
  }).length);

  const chipOn =
    'font-size:12px;font-weight:500;color:#a87a58;background:rgba(196,145,106,.12);border:1px solid rgba(196,145,106,.4);border-radius:16px;padding:5px 12px;cursor:pointer;font-family:inherit';
  const chipOff =
    'font-size:12px;font-weight:500;color:#2c2825;background:#fff;border:1px solid rgba(0,0,0,.1);border-radius:16px;padding:5px 12px;cursor:pointer;font-family:inherit';
  const scoreColor = (s: number) => (s >= 8 ? '#c4916a' : '#7a7268');
  const icpColor = (s: number) => (s >= 80 ? '#4a9c6e' : '#b98a2e');
</script>

<div use:link style="height:100vh;overflow-y:auto;background:#f7f5f2">
  <!-- app bar -->
  <div style="height:52px;background:#ffffff;border-bottom:1px solid rgba(0,0,0,.06);display:flex;align-items:center;gap:14px;padding:0 24px;position:sticky;top:0;z-index:50">
    <div style="width:22px;height:22px;border-radius:6px;background:linear-gradient(135deg,#c4916a,#a87a58)"></div>
    <a href="/" style="font-size:15px;font-weight:600;letter-spacing:-.01em;color:#2c2825;text-decoration:none">Candid</a>
    <div style="display:flex;gap:2px;margin-left:16px">
      <span style="font-size:13px;font-weight:500;color:#c4916a;background:rgba(196,145,106,.09);padding:6px 12px;border-radius:7px">Origination</span>
      <a href="/" style="font-size:13px;color:#7a7268;padding:6px 12px;text-decoration:none">Radar</a>
    </div>
    <div style="margin-left:auto;display:flex;align-items:center;gap:12px">
      <span style="display:flex;align-items:center;gap:7px;background:rgba(74,156,110,.09);border-radius:8px;padding:5px 10px">
        <span style="width:6px;height:6px;border-radius:50%;background:#4a9c6e;animation:livedot 1.6s ease infinite"></span>
        <span style="font-family:'JetBrains Mono',monospace;font-size:9px;font-weight:600;color:#4a9c6e">LIVE</span>
      </span>
    </div>
  </div>

  {#if loadError}
    <div style="padding:40px;font-family:'JetBrains Mono',monospace;font-size:12px;color:#c45a4a">
      failed to load: {loadError} · <a href="/">back to radar</a>
    </div>
  {:else if data}
    <div style="padding:22px 28px 28px;max-width:1400px;margin:0 auto">
      <div style="display:flex;align-items:flex-start;gap:20px">
        <div>
          <div style="font-size:20px;font-weight:600;letter-spacing:-.02em;color:#2c2825">{data.title}</div>
          <div style="font-size:13px;color:#7a7268;margin-top:2px">{data.subtitle}</div>
        </div>
        <div style="margin-left:auto;display:flex;gap:16px">
          <div style="text-align:right"><div style="font-family:'JetBrains Mono',monospace;font-size:18px;font-weight:600;color:#2c2825">{visibleRows.length}</div><div style="font-size:11px;color:#a39e96">open matches</div></div>
          <div style="text-align:right"><div style="font-family:'JetBrains Mono',monospace;font-size:18px;font-weight:600;color:#c4916a">{next30}</div><div style="font-size:11px;color:#a39e96">next 30 days</div></div>
        </div>
      </div>

      <!-- facet bar: the pivot -->
      <div style="display:flex;align-items:center;gap:8px;margin:16px 0 14px;flex-wrap:wrap">
        <button style={confFilter === null ? chipOff : chipOn} onclick={() => (confFilter = null)}>Conference · {confFilter ?? 'Any'}{confFilter ? ' ✕' : ''}</button>
        {#each data.conferences as c (c)}
          {#if confFilter !== c}
            <button style={chipOff} onclick={() => (confFilter = c)}>{c}</button>
          {/if}
        {/each}
        <span style="width:1px;height:20px;background:rgba(0,0,0,.08)"></span>
        <button style={icpMin !== null ? chipOn : chipOff} onclick={() => (icpMin = icpMin === null ? 70 : null)}>ICP ≥ 70{icpMin !== null ? ' ✕' : ''}</button>
        <button style={windowDays !== null ? chipOn : chipOff} onclick={() => (windowDays = windowDays === null ? 180 : null)}>Event within 180 days{windowDays !== null ? ' ✕' : ''}</button>
        <span style="font-size:12px;color:#a39e96;margin-left:auto">Pivot: filter by a conference to plan a trip, or click a project to chase a deal</span>
      </div>

      <!-- table -->
      <div style="background:#fff;border:1px solid rgba(0,0,0,.07);border-radius:12px;overflow:hidden;box-shadow:0 1px 3px rgba(0,0,0,.04)">
        <div style="display:grid;grid-template-columns:64px 240px 1fr 300px;gap:14px;padding:9px 18px;background:#faf6f1;border-bottom:1px solid rgba(0,0,0,.06)">
          <span style="font-family:'JetBrains Mono',monospace;font-size:9.5px;font-weight:600;letter-spacing:.06em;color:#a39e96">TIMING</span>
          <span style="font-family:'JetBrains Mono',monospace;font-size:9.5px;font-weight:600;letter-spacing:.06em;color:#a39e96">PERSON</span>
          <span style="font-family:'JetBrains Mono',monospace;font-size:9.5px;font-weight:600;letter-spacing:.06em;color:#a39e96">LIVE PROJECT — WHY NOW</span>
          <span style="font-family:'JetBrains Mono',monospace;font-size:9.5px;font-weight:600;letter-spacing:.06em;color:#a39e96">WHERE YOU'LL MEET</span>
        </div>
        {#each groups as g (g.id)}
          <div style="padding:7px 18px;background:rgba(196,145,106,.06);border-bottom:1px solid rgba(0,0,0,.05);font-family:'JetBrains Mono',monospace;font-size:10px;font-weight:600;letter-spacing:.05em;color:#a87a58">{g.label}</div>
          {#each g.rows as r (r.id)}
            {@const d = daysOut(r.moment.date)}
            <div style="display:grid;grid-template-columns:64px 240px 1fr 300px;gap:14px;padding:14px 18px;border-bottom:1px solid rgba(0,0,0,.05);align-items:center;{r.highlight ? 'background:rgba(196,145,106,.04)' : ''}">
              <div>
                <div style="font-family:'JetBrains Mono',monospace;font-size:15px;font-weight:600;color:{scoreColor(r.score)}">{r.score.toFixed(1)}</div>
                <div style="font-size:10px;color:#a39e96">{d >= 0 ? `in ${d} days` : `${-d} days ago`}</div>
              </div>
              <div>
                <div style="font-size:13.5px;font-weight:600;color:#2c2825">{r.person.name} <span style="font-family:'JetBrains Mono',monospace;font-size:10.5px;font-weight:600;color:{icpColor(r.person.icpScore)};margin-left:4px">ICP {r.person.icpScore}</span></div>
                <div style="font-size:11.5px;color:#7a7268">{r.person.title} · {r.person.company}</div>
              </div>
              <div>
                <div style="display:flex;align-items:center;gap:7px;flex-wrap:wrap">
                  {#if r.project.id}
                    <a href="/radar/project/{r.project.id}" style="font-size:12.5px;font-weight:600;color:#2c2825;text-decoration:underline;text-decoration-color:rgba(196,145,106,.5);text-underline-offset:2px">{r.project.name}</a>
                  {:else}
                    <span style="font-size:12.5px;font-weight:600;color:#2c2825">{r.project.name}</span>
                  {/if}
                  {#if r.project.capacityMW > 0}<span style="font-family:'JetBrains Mono',monospace;font-size:10.5px;color:#7a7268">{r.project.capacityMW.toLocaleString()} MW</span>{/if}
                  <span style="font-family:'JetBrains Mono',monospace;font-size:9px;font-weight:600;letter-spacing:.04em;color:{r.project.stageColor};background:{r.project.stageColor}1f;padding:1px 7px;border-radius:3px">{r.project.stageLabel}</span>
                  <span style="font-family:'JetBrains Mono',monospace;font-size:8.5px;font-weight:500;color:{r.project.confidence === 'HIGH' ? '#4a9c6e' : r.project.confidence === 'MED' ? '#b98a2e' : '#c45a4a'};border:1px solid currentColor;padding:1px 5px;border-radius:3px;opacity:.9">{r.project.confidence}</span>
                </div>
                <div style="font-size:11.5px;color:#7a7268;margin-top:2px">{r.project.whyNow}</div>
              </div>
              <div>
                <div style="font-size:12px;font-weight:500;color:#2c2825">{r.moment.conference} · {fmtMeetDate(r.moment.date)}{r.moment.time ? `, ${r.moment.time}` : ''}</div>
                <div style="font-size:11.5px;color:#a39e96;font-style:italic">"{r.moment.sessionTitle}"</div>
              </div>
            </div>
          {/each}
        {/each}
        {#if !groups.length}
          <div style="padding:28px 18px;font-size:13px;color:#a39e96">No matches with these filters — widen the event window or drop the ICP floor.</div>
        {/if}
      </div>
      <div style="font-size:12px;color:#a39e96;margin-top:12px">scores blend ICP fit, stage momentum, and days until you meet · project links open the full stitched story</div>
    </div>
  {:else}
    <div style="padding:40px;font-family:'JetBrains Mono',monospace;font-size:12px;color:#a39e96">loading…</div>
  {/if}
</div>
