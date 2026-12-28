<script lang="ts">
  import { resolve } from '$app/paths';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { focusFormError } from '#lib/editing/focusError.js';
  import ModelInventoryWorkspace from '../provider-models/ModelInventoryWorkspace.svelte';
  import type { ProviderEditor } from '../providerEditor.svelte';

  let { editor }: { editor: ProviderEditor } = $props();

  let manualNames = $state('');
  let declaring = $state(false);
  const providerId = $derived(editor.snapshot.data?.provider.id ?? '');
  const busy = $derived(Boolean(editor.view.busy || editor.view.refreshPending || editor.snapshot.isPlaceholderData));

  async function declare(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    declaring = true;
    try {
      if (await editor.declareModels(manualNames)) manualNames = '';
    } finally {
      declaring = false;
    }
    await focusFormError(form);
  }
</script>

<section class="card stack">
  <div class="heading">
    <h2>Models</h2>
    <div class="heading-actions">
      {#if providerId}
        <a class="button button-secondary" href={`${resolve('models')}?provider=${encodeURIComponent(providerId)}`}>
          Open in Models
        </a>
      {/if}
      {#if editor.canManage}
        <Button
          variant="primary"
          busy={editor.view.busy === 'detail-discover' && !declaring}
          disabled={busy}
          onclick={editor.discoverModels}
        >
          Refresh models
        </Button>
      {/if}
    </div>
  </div>

  {#if providerId}
    <ModelInventoryWorkspace scopedProviderId={providerId} externalBusy={busy} onProviderMutated={editor.refresh} />
  {/if}

  {#if editor.canManage}
    <Advanced label="Add models manually" open={Boolean(editor.view.fieldErrors.manualModelNames)}>
      <form class="stack" onsubmit={declare}>
        <TextareaField
          label="Upstream model identifiers"
          bind:value={manualNames}
          rows={3}
          hint="One model ID per line"
          error={editor.view.fieldErrors.manualModelNames}
          disabled={busy}
        />
        <div>
          <Button type="submit" busy={declaring} disabled={busy}>Add models</Button>
        </div>
      </form>
    </Advanced>
  {/if}
</section>

<style>
  section {
    padding: var(--pad-card);
    margin-top: var(--space);
  }
  .heading {
    display: flex;
    flex-wrap: wrap;
    justify-content: space-between;
    align-items: center;
    gap: 0.75rem;
  }
  .heading-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
  }
</style>
