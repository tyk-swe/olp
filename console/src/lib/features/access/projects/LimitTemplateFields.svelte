<script lang="ts">
  import NamedLimitFields from '#lib/features/budgets/NamedLimitFields.svelte';
  import type { NamedLimitRow } from '#lib/features/budgets/namedLimits.js';

  let {
    form = $bindable(),
    disabled = false
  }: { form: NamedLimitRow[]; disabled?: boolean } = $props();
</script>

<NamedLimitFields kind="template" bind:form {disabled} />
