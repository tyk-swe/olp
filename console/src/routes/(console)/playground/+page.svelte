<script lang="ts">
  import { page } from '$app/state';
  import PlaygroundPage from '#lib/features/playground/PlaygroundPage.svelte';

  const initialRoute = $derived(page.url.searchParams.get('route') ?? page.url.searchParams.get('model') ?? '');
  const initialSurface = $derived(page.url.searchParams.get('surface') ?? '');
  const initialOperation = $derived(page.url.searchParams.get('operation') ?? '');
  const hydrationKey = $derived(`${initialRoute}\0${initialSurface}\0${initialOperation}`);
</script>

{#key hydrationKey}
  <PlaygroundPage {initialRoute} {initialSurface} {initialOperation} />
{/key}
