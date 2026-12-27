<script lang="ts">
  import { page } from '$app/state';
  import GuardrailsPage from '#lib/features/guardrails/GuardrailsPage.svelte';
  import type { TestDrawerMode } from '#lib/features/guardrails/GuardrailTestDrawer.svelte';

  const testParam = $derived(page.url.searchParams.get('test'));
  const initialTestMode = $derived<TestDrawerMode | null>(
    testParam === 'preview' || testParam === 'try' ? testParam : null
  );
</script>

<GuardrailsPage tab="attachments" {initialTestMode} />
