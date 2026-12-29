<script lang="ts">
  import PolicyFields from './PolicyFields.svelte';
  import { type PolicyForm } from './policy';

  let {
    form = $bindable(),
    prefix,
    projectId = '',
    disabled = false
  }: { form: PolicyForm; prefix: string; projectId?: string; disabled?: boolean } = $props();
</script>

<PolicyFields bind:form {prefix} {projectId} {disabled} hideInlineOverrides />
