<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import type { Provider } from '#lib/domain/providers/api.js';
  import type { ProviderEditor } from './providerEditor.svelte';
  import { providerDisabled } from './providerReadiness';
  import { formatDate, stateLabel } from '#lib/format.js';
  let { current, editor, canSave }: { current: Provider; editor: ProviderEditor; canSave: boolean } = $props();
  const editorView = $derived(editor.view);
  const busy = $derived(editorView.busy);
  const canManage = $derived(editor.canManage);
  const dirty = $derived(editorView.dirty);
  const pendingRefresh = $derived(editorView.refreshPending);
  const disabledProvider = $derived(providerDisabled(current));
  const hasDraft = $derived(current.state === 'draft' || (current.state === 'active' && current.pending_activation));
  async function disable() {
    if (
      !(await confirmAction({
        title: `Disable ${current.name}?`,
        body: `Revision ${current.active_revision} stops serving as soon as the next runtime generation is published.`,
        confirmLabel: 'Disable',
        danger: true
      }))
    )
      return;
    await editor.disable();
  }
</script>

{#if hasDraft}
  {#if !current.enabled_model_count}<p class="live-note">Enable at least one model to activate this provider.</p>{/if}
  {#if !current.connector_ready}<p class="live-note">
      This build carries no connector for {stateLabel(current.configuration.kind)}
      providers, so the draft cannot be activated.
    </p>{/if}
{:else if disabledProvider}
  <p class="live-note">This provider is disabled. No revision is serving traffic. You can edit it while disabled.</p>
{:else if current.active_revision != null}
  <p class="live-note">
    Revision {current.active_revision} is live. No changes are pending.
  </p>
{/if}
<div class="form-actions is-sticky">
  <Button
    variant="primary"
    busy={busy === 'save' || (!disabledProvider && busy === 'detail-activate')}
    onclick={editor.saveAndApply}
    disabled={!canManage || Boolean(busy) || !canSave || pendingRefresh}
  >
    {disabledProvider ? 'Save' : 'Save & apply'}
  </Button>
  <Button
    variant="quiet"
    busy={busy === 'detail-probe'}
    onclick={editor.probe}
    disabled={!canManage || Boolean(busy) || dirty || !canSave}
  >
    Test connection
  </Button>
  {#if canManage && disabledProvider}
    <Button
      variant="primary"
      busy={busy === 'detail-activate'}
      onclick={editor.activate}
      disabled={Boolean(busy) ||
        pendingRefresh ||
        dirty ||
        !canSave ||
        !current.enabled_model_count ||
        !current.connector_ready}
    >
      Reactivate
    </Button>
  {:else if canManage && current.active_revision != null}
    <Button variant="danger" busy={busy === 'detail-disable' || undefined} onclick={disable} disabled={Boolean(busy)}>
      {busy === 'detail-disable' ? 'Disabling…' : 'Disable'}
    </Button>
  {/if}
</div>
{#if pendingRefresh}
  <div class="notice">
    <Callout tone="warning">
      <p role="status">The provider change succeeded. The view may be out of date.</p>
      {#snippet actions()}<Button
          small
          busy={busy === 'refresh'}
          disabled={Boolean(busy)}
          onclick={editor.retryRefresh}
        >
          Retry refresh
        </Button>{/snippet}
    </Callout>
  </div>
{/if}
<FormErrorSummary
  message={editorView.referenceConflict
    ? `${editorView.referenceConflict} Retarget every route that still uses this provider's models, and let live media jobs finish, before disabling it.`
    : undefined}
/>
{#if current.last_probe_at}<p class="live-note">
    Last probe {stateLabel(current.last_probe_status)} on {formatDate(current.last_probe_at)}. {current.last_probe_detail}
  </p>{/if}

<style>
  .live-note,
  .notice {
    margin-top: 1rem;
  }

  .live-note {
    color: var(--foreground-muted);
  }

  .form-actions {
    margin-top: 1rem;
  }
</style>
