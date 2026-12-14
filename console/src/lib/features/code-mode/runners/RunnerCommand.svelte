<script lang="ts">
  import CopyButton from '#lib/components/CopyButton.svelte';

  let { command }: { command: string } = $props();
  const value = $derived(`olp-runner ${command}`);
</script>

<div class="page-actions">
  <code>{value}</code>
  <CopyButton {value} ariaLabel={`Copy ${command.split(' ')[0]} command`} />
</div>

<style>
  code {
    flex: 1 1 15rem;
    overflow-wrap: anywhere;
  }
</style>
