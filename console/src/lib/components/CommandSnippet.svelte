<script lang="ts">
  import CopyButton from './CopyButton.svelte';

  let { value, ariaLabel }: { value: string; ariaLabel?: string } = $props();
  const context = $derived(ariaLabel ? ariaLabel.replace(/^Copy\s+/i, '') : value);
</script>

<div class="page-actions">
  <code>{value}</code>
  <CopyButton {value} {context} />
</div>
