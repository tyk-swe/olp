<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import type { ProviderEditor } from '../providerEditor.svelte';
  import ProviderModelList from './ProviderModelList.svelte';
  let { editor }: { editor: ProviderEditor } = $props();
  let manualNames = $state('');
  const busy = $derived(Boolean(editor.view.busy || editor.view.refreshPending || editor.snapshot.isPlaceholderData));
  async function declare() {
    if (await editor.declareModels(manualNames)) manualNames = '';
  }
</script>

<section class="card stack">
  <div class="heading">
    <h2>Models</h2>
    {#if editor.canManage}
      <Button busy={editor.view.busy === 'detail-discover'} disabled={busy} onclick={editor.discoverModels}>
        Refresh models
      </Button>
    {/if}
  </div>
  <ProviderModelList
    items={editor.snapshot.data?.items ?? []}
    {busy}
    busyAction={editor.view.busy}
    canManage={editor.canManage}
    toggle={editor.toggleModel}
    bind:manualNames
    {declare}
    error={editor.view.fieldErrors.manualModelNames}
  />
</section>

<style>
  section {
    padding: var(--pad-card);
    margin-top: var(--space);
  }
  .heading {
    display: flex;
    justify-content: space-between;
    align-items: center;
  }
</style>
