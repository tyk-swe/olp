<script lang="ts">
  import GuardrailsPage from '#lib/features/guardrails/GuardrailsPage.svelte';
  import { useGuardrailsTestDrawerUrl } from '#lib/features/guardrails/testDrawerUrl.svelte.js';

  const testDrawerUrl = useGuardrailsTestDrawerUrl('analytics');
</script>

<GuardrailsPage
  tab="analytics"
  initialTestMode={testDrawerUrl.initialTestMode}
  onCloseTestDrawer={testDrawerUrl.clearTestParam}
/>
