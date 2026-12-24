<script lang="ts">
  import { onDestroy } from 'svelte';
  import ConfirmDialog from '#lib/components/ConfirmDialog.svelte';
  import { unsavedChangesPrompt } from './unsavedChangesPrompt.svelte.js';

  onDestroy(() => {
    unsavedChangesPrompt.current?.finish(false);
  });
</script>

{#if unsavedChangesPrompt.current}
  {#key unsavedChangesPrompt.current.id}
    {@const prompt = unsavedChangesPrompt.current}
    <ConfirmDialog
      title={prompt.title}
      body={prompt.body}
      confirmLabel={prompt.confirmLabel}
      danger
      onSettle={(confirmed) => prompt?.finish(confirmed)}
      onClose={() => prompt?.finish(false)}
    />
  {/key}
{/if}
