<script lang="ts">
  // Compact provenance pill for the map shell, which has no room for the full
  // footer. Click opens the same numbers as a card.
  import { fmtBytes, fmtCount, fmtYear, loadCorpus, type Corpus } from './types';

  let corpus = $state<Corpus | null>(null);
  let open = $state(false);

  loadCorpus()
    .then((c) => (corpus = c))
    .catch(() => (corpus = null));

  const summary = $derived(
    corpus
      ? [
          corpus.raw ? fmtBytes(corpus.raw.bytes) : null,
          `${fmtCount(corpus.records.observationCount)} records`,
          `${corpus.records.sourceCount} sources`,
        ]
          .filter(Boolean)
          .join(' · ')
      : ''
  );
</script>

<svelte:window onkeydown={(e) => e.key === 'Escape' && (open = false)} />

{#if corpus}
  <div style="position:relative;flex-shrink:0">
    <button
      onclick={() => (open = !open)}
      aria-expanded={open}
      title="What this graph was built from"
      style="display:flex;align-items:center;gap:7px;background:{open ? 'rgba(196,145,106,.14)' : 'rgba(0,0,0,.03)'};border:1px solid {open ? 'rgba(196,145,106,.45)' : 'rgba(0,0,0,.1)'};border-radius:8px;padding:5px 10px;cursor:pointer;white-space:nowrap"
    >
      <span style="font-family:'JetBrains Mono',monospace;font-size:8.5px;font-weight:600;letter-spacing:.05em;color:#a87a58">BUILT FROM</span>
      <span style="font-family:'JetBrains Mono',monospace;font-size:10px;font-weight:600;color:#2c2825">{summary}</span>
    </button>

    {#if open}
      <!-- fixed, not absolute: the radar header scrolls horizontally, and an
           absolutely-positioned card would be clipped by that overflow. -->
      <div style="position:fixed;top:76px;right:18px;width:380px;background:#2c2825;color:#d8d4ce;border-radius:12px;box-shadow:0 10px 32px rgba(0,0,0,.28);padding:16px 18px 17px;z-index:60">
        <div style="display:flex;align-items:baseline;gap:8px">
          <span style="font-family:'JetBrains Mono',monospace;font-size:9.5px;font-weight:600;letter-spacing:.07em;color:#c4916a">WHAT THIS WAS BUILT FROM</span>
          <button onclick={() => (open = false)} aria-label="Close" style="margin-left:auto;border:0;background:transparent;color:#8a8279;font-size:15px;line-height:1;cursor:pointer">×</button>
        </div>

        <div style="display:grid;grid-template-columns:1fr 1fr;gap:12px 14px;margin-top:13px">
          {#if corpus.raw}
            <div>
              <div style="font-family:'JetBrains Mono',monospace;font-size:17px;font-weight:600;color:#faf6f1">{fmtBytes(corpus.raw.bytes)}</div>
              <div style="font-size:10.5px;color:#8a8279">raw source data · {fmtCount(corpus.raw.fileCount)} files</div>
            </div>
          {/if}
          <div>
            <div style="font-family:'JetBrains Mono',monospace;font-size:17px;font-weight:600;color:#faf6f1">{fmtCount(corpus.records.observationCount)}</div>
            <div style="font-size:10.5px;color:#8a8279">source records · {corpus.records.datasetCount} datasets</div>
          </div>
          <div>
            <div style="font-family:'JetBrains Mono',monospace;font-size:17px;font-weight:600;color:#faf6f1">{fmtCount(corpus.graph.edgeCount)}</div>
            <div style="font-size:10.5px;color:#8a8279">graph edges</div>
          </div>
          <div>
            <div style="font-family:'JetBrains Mono',monospace;font-size:17px;font-weight:600;color:#faf6f1">{fmtCount(corpus.graph.companyCount)}</div>
            <div style="font-size:10.5px;color:#8a8279">companies resolved</div>
          </div>
        </div>

        <div style="display:flex;flex-wrap:wrap;gap:5px;margin-top:14px">
          {#each corpus.sources as s (s.id)}
            <span
              title="{s.recordCount.toLocaleString()} records"
              style="display:inline-flex;align-items:center;gap:5px;background:rgba(255,255,255,.05);border:1px solid rgba(255,255,255,.1);border-radius:6px;padding:3px 7px;font-family:'JetBrains Mono',monospace;font-size:9px"
            >
              <span style="width:6px;height:6px;border-radius:50%;background:{s.color}"></span>{s.label} · {fmtCount(s.recordCount)}
            </span>
          {/each}
        </div>

        <div style="font-size:10.5px;color:#8a8279;line-height:1.55;margin-top:13px">
          {fmtCount(corpus.graph.crossSourceMerges)} project identities merged across sources that share no key.
          Dates span {fmtYear(corpus.records.earliestActivityOn)}–{fmtYear(corpus.records.latestActivityOn)},
          filed and planned. Rebuilt {corpus.generatedAt.slice(0, 10)}.
        </div>
      </div>
    {/if}
  </div>
{/if}
