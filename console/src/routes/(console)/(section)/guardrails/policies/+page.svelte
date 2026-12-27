<script lang="ts">
  import GuardrailsPage from '#lib/features/guardrails/GuardrailsPage.svelte';
  import { useGuardrailsTestDrawerUrl } from '#lib/features/guardrails/testDrawerUrl.svelte.js';

  const testDrawerUrl = useGuardrailsTestDrawerUrl('policies');
</script>

<GuardrailsPage
  tab="policies"
  initialTestMode={testDrawerUrl.initialTestMode}
  onCloseTestDrawer={testDrawerUrl.clearTestParam}
/>
