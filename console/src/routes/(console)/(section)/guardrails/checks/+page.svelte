<script lang="ts">
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import GuardrailsPage from '#lib/features/guardrails/GuardrailsPage.svelte';
  import type { TestDrawerMode } from '#lib/features/guardrails/GuardrailTestDrawer.svelte';

  const testParam = $derived(page.url.searchParams.get('test'));
  const initialTestMode = $derived<TestDrawerMode | null>(
    testParam === 'preview' || testParam === 'try' ? testParam : null
  );
  const initialCredentialsOpen = $derived(page.url.searchParams.get('credentials') === '1');

  function clearTestParam() {
    if (!page.url.searchParams.has('test')) return;
    const search = new URLSearchParams([...page.url.searchParams].filter(([key]) => key !== 'test')).toString();
    void goto(resolve(`guardrails/checks${search ? `?${search}` : ''}`), { replace: true, reset: false });
  }
</script>

<GuardrailsPage tab="checks" {initialTestMode} {initialCredentialsOpen} onCloseTestDrawer={clearTestParam} />
