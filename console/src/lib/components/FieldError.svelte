<script lang="ts">
  let { id, message, class: className = '' }: { id: string; message: string | undefined; class?: string } = $props();
</script>

{#if message}
  <p {id} class={['field-error', className]} role="alert">{message}</p>
{/if}
