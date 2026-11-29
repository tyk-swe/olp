<script lang="ts">
  import CopyButton from '#lib/components/CopyButton.svelte';

  let { id }: { id: string } = $props();
</script>

<code>{id}</code>
<CopyButton value={id} ariaLabel={`Copy provider request ID ${id}`} />
