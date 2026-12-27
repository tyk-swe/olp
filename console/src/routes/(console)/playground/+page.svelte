<script lang="ts">
  import { page } from '$app/state';
  import PlaygroundPage from '#lib/features/playground/PlaygroundPage.svelte';

  const initialRoute = $derived(page.url.searchParams.get('route') ?? page.url.searchParams.get('model') ?? '');
  const initialSurface = $derived(page.url.searchParams.get('surface') ?? '');
  const initialOperation = $derived(page.url.searchParams.get('operation') ?? '');
  const initialPrompt = $derived(page.url.searchParams.get('prompt') ?? '');
  const initialRevision = $derived(page.url.searchParams.get('revision') ?? '');
  const initialReplayRequestId = $derived(page.url.searchParams.get('replay_request_id') ?? '');
  const hydrationKey = $derived(
    `${initialRoute}\0${initialSurface}\0${initialOperation}\0${initialPrompt}\0${initialRevision}\0${initialReplayRequestId}`
  );
</script>

{#key hydrationKey}
  <PlaygroundPage
    {initialRoute}
    {initialSurface}
    {initialOperation}
    {initialPrompt}
    {initialRevision}
    {initialReplayRequestId}
  />
{/key}
