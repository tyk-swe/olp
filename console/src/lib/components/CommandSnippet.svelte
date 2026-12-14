<script lang="ts">
  import CopyButton from './CopyButton.svelte';

  let { value, ariaLabel }: { value: string; ariaLabel?: string } = $props();
</script>

<div class="page-actions">
  <code>{value}</code>
  <CopyButton {value} ariaLabel={ariaLabel ?? `Copy ${value}`} />
</div>
