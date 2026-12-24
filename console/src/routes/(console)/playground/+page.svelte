<script lang="ts">
  import { page } from '$app/state';
  import PlaygroundPage from '#lib/features/playground/PlaygroundPage.svelte';

  const initialRoute = $derived(page.url.searchParams.get('route') ?? page.url.searchParams.get('model') ?? '');
</script>

{#key initialRoute}
  <PlaygroundPage {initialRoute} />
{/key}
