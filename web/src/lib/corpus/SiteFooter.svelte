<script lang="ts">
  // Provenance band: how much public data the graph was assembled from, and
  // which sources it came from. Every figure is counted by the pipeline, so it
  // moves on its own with each run.
  import { fmtBytes, fmtCount, fmtYear, loadCorpus, type Corpus } from './types';

  let corpus = $state<Corpus | null>(null);
  loadCorpus()
    .then((c) => (corpus = c))
    .catch(() => (corpus = null)); // provenance is a bonus; never break the page

  const headline = $derived(
    corpus
      ? [
          corpus.raw ? { value: fmtBytes(corpus.raw.bytes), label: 'raw source data' } : null,
          corpus.raw ? { value: fmtCount(corpus.raw.fileCount), label: 'files parsed' } : null,
          { value: fmtCount(corpus.records.observationCount), label: 'source records' },
          { value: String(corpus.records.sourceCount), label: 'public sources' },
          { value: String(corpus.records.datasetCount), label: 'dataset families' },
          { value: fmtCount(corpus.graph.edgeCount), label: 'graph edges' },
          { value: fmtCount(corpus.graph.companyCount), label: 'companies resolved' },
        ].filter((s) => s !== null)
      : []
  );
</script>

{#if corpus}
  <footer style="background:#2c2825;color:#d8d4ce;padding:26px 32px 30px;margin-top:8px">
    <div style="max-width:1200px;margin:0 auto">
      <div style="display:flex;align-items:baseline;gap:10px;flex-wrap:wrap">
        <span style="font-family:'JetBrains Mono',monospace;font-size:10px;font-weight:600;letter-spacing:.08em;color:#c4916a">WHAT THIS WAS BUILT FROM</span>
        <span style="font-size:11.5px;color:#8a8279">every figure below is counted by the pipeline, not asserted</span>
      </div>

      <div style="display:flex;flex-wrap:wrap;gap:26px 34px;margin-top:16px">
        {#each headline as stat (stat.label)}
          <div>
            <div style="font-family:'JetBrains Mono',monospace;font-size:21px;font-weight:600;color:#faf6f1;letter-spacing:-.01em">{stat.value}</div>
            <div style="font-size:11px;color:#8a8279;margin-top:2px">{stat.label}</div>
          </div>
        {/each}
      </div>

      <div style="display:flex;flex-wrap:wrap;gap:7px;margin-top:20px">
        {#each corpus.sources as s (s.id)}
          {@const chip = `${s.label} · ${fmtCount(s.recordCount)}`}
          {#if s.homepageUrl}
            <a
              href={s.homepageUrl}
              target="_blank"
              rel="noopener noreferrer"
              title="{s.recordCount.toLocaleString()} records across {s.datasetCount} dataset{s.datasetCount === 1 ? '' : 's'}"
              style="display:inline-flex;align-items:center;gap:7px;background:rgba(255,255,255,.05);border:1px solid rgba(255,255,255,.1);border-radius:7px;padding:4px 10px;font-family:'JetBrains Mono',monospace;font-size:10px;color:#d8d4ce;text-decoration:none"
            >
              <span style="width:7px;height:7px;border-radius:50%;background:{s.color}"></span>{chip}
            </a>
          {:else}
            <span
              title="{s.recordCount.toLocaleString()} records across {s.datasetCount} dataset{s.datasetCount === 1 ? '' : 's'}"
              style="display:inline-flex;align-items:center;gap:7px;background:rgba(255,255,255,.05);border:1px solid rgba(255,255,255,.1);border-radius:7px;padding:4px 10px;font-family:'JetBrains Mono',monospace;font-size:10px;color:#d8d4ce"
            >
              <span style="width:7px;height:7px;border-radius:50%;background:{s.color}"></span>{chip}
            </span>
          {/if}
        {/each}
      </div>

      <div style="font-size:11.5px;color:#8a8279;line-height:1.6;margin-top:18px;max-width:900px">
        {fmtCount(corpus.graph.ownershipEdgeCount)} FERC ownership and affiliation edges resolved
        {fmtCount(corpus.graph.projectCount)} project identities, merging
        {fmtCount(corpus.graph.crossSourceMerges)} of them across sources that never share a key.
        Conference coverage adds {fmtCount(corpus.graph.speakerCount)} speakers across
        {fmtCount(corpus.graph.sessionCount)} sessions at {corpus.graph.eventCount} events.
        Records carry dates from {fmtYear(corpus.records.earliestActivityOn)} through
        {fmtYear(corpus.records.latestActivityOn)} — historical filings plus planned in-service dates.
        Rebuilt {corpus.generatedAt.slice(0, 10)}.
      </div>
    </div>
  </footer>
{/if}
