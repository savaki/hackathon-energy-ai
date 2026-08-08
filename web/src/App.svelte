<script lang="ts">
  import RadarHome from './lib/radar/RadarHome.svelte';
  import ProjectDetail from './lib/detail/ProjectDetail.svelte';
  import MeetPage from './lib/meet/MeetPage.svelte';
  import { route } from './lib/router.svelte';

  const projectId = $derived(route.path.match(/^\/radar\/project\/([^/]+)\/?$/)?.[1] ?? null);
  const isMeet = $derived(/^\/meet\/?$/.test(route.path));
</script>

{#if projectId}
  {#key projectId}
    <ProjectDetail id={projectId} />
  {/key}
{:else if isMeet}
  <MeetPage />
{:else}
  <RadarHome />
{/if}
