<script lang="ts">
  import { page } from '$app/state';
  import GuardrailsPage from '#lib/features/guardrails/GuardrailsPage.svelte';
  import { useGuardrailsTestDrawerUrl } from '#lib/features/guardrails/testDrawerUrl.svelte.js';

  const testDrawerUrl = useGuardrailsTestDrawerUrl('checks');
  const initialCredentialsOpen = $derived(page.url.searchParams.get('credentials') === '1');
</script>

<GuardrailsPage
  tab="checks"
  initialTestMode={testDrawerUrl.initialTestMode}
  {initialCredentialsOpen}
  onCloseTestDrawer={testDrawerUrl.clearTestParam}
/>
