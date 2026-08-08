<script lang="ts">
  import RadarHome from './lib/radar/RadarHome.svelte';
  import ProjectDetail from './lib/detail/ProjectDetail.svelte';
  import MeetPage from './lib/meet/MeetPage.svelte';
  import CalendarPage from './lib/signal/CalendarPage.svelte';
  import WatchingPage from './lib/watch/WatchingPage.svelte';
  import { route } from './lib/router.svelte';

  const projectId = $derived(route.path.match(/^\/radar\/project\/([^/]+)\/?$/)?.[1] ?? null);
  const isMeet = $derived(/^\/meet\/?$/.test(route.path));
  const isSignal = $derived(/^\/signal\/?$/.test(route.path));
  const isWatching = $derived(/^\/watching\/?$/.test(route.path));
</script>

{#if projectId}
  {#key projectId}
    <ProjectDetail id={projectId} />
  {/key}
{:else if isMeet}
  <MeetPage />
{:else if isSignal}
  <CalendarPage />
{:else if isWatching}
  <WatchingPage />
{:else}
  <RadarHome />
{/if}
