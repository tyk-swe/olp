<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { requestRetainedReconciliation, submitRetainedEvidence, type ProviderResource } from './api';
  import { parseRetainedEvidence, draftRetainedEvidence } from './lifecycle';

  type RetainedField = 'hint' | 'evidence';
  const reconciliationServerFields: Readonly<Record<string, RetainedField>> = { upstream_id: 'hint' };
  const evidenceServerFields: Readonly<Record<string, RetainedField>> = {
    evidence: 'evidence',
    quantities: 'evidence',
    model: 'evidence'
  };

  let {
    resource,
    stale = false,
    working = $bindable(false),
    changed
  }: { resource: ProviderResource; stale?: boolean; working?: boolean; changed: () => void } = $props();
  const access = useRole();
  const canReconcile = $derived(access.allows('POST /api/v1/provider-resources/{id}/reconcile'));
  const canEvidence = $derived(access.allows('POST /api/v1/provider-resources/{id}/usage-evidence'));
  let hint = $state('');
  let evidence = $state('');
  const controlAction = useAction<RetainedField>();
  let section = $state<HTMLElement>();
  const busy = $derived(controlAction.busy || stale);
  let previousResourceId: string | undefined;
  $effect(() => {
    const currentId = resource.id;
    if (previousResourceId !== undefined && currentId !== previousResourceId) {
      hint = '';
      evidence = '';
      controlAction.reset();
    }
    previousResourceId = currentId;
  });
  $effect(() => {
    working = controlAction.busy;
    return () => {
      working = false;
    };
  });

  function draftEvidence() {
    evidence = draftRetainedEvidence(resource);
    controlAction.reset();
  }

  async function reconcile() {
    if (busy || !canReconcile) return;
    const selectedId = resource.id;
    const scheduled = await controlAction.run(
      () => requestRetainedReconciliation(selectedId, hint),
      () => {
        if (resource.id !== selectedId) return;
        notify('Reconciliation scheduled. Refresh to inspect settlement progress.');
        changed();
      },
      {
        key: 'reconcile',
        failure: (error) =>
          resource.id === selectedId ? errorMessage(error, 'Reconciliation could not be scheduled.') : '',
        serverFields: reconciliationServerFields
      }
    );
    if (!scheduled) await focusFormError(section);
  }

  async function submitEvidence(event: SubmitEvent) {
    event.preventDefault();
    if (busy || !canEvidence) return;
    const checked = parseRetainedEvidence(evidence);
    if (!controlAction.check(checked)) return focusFormError(section);
    const selectedId = resource.id;
    const recorded = await controlAction.run(
      () => submitRetainedEvidence(selectedId, checked.value),
      (result) => {
        if (resource.id !== selectedId) return;
        notify(`Usage evidence recorded. Settlement ${result.settlement_status ?? 'pending'}.`);
        changed();
      },
      {
        key: 'evidence',
        failure: (error) =>
          resource.id === selectedId ? errorMessage(error, 'Usage evidence could not be recorded.') : '',
        serverFields: evidenceServerFields
      }
    );
    if (!recorded) await focusFormError(section);
  }
</script>

<section bind:this={section} class="card stack-card" aria-label="Retained resource settlement controls">
  <h2>Settlement · <code>{resource.id}</code></h2>
  <dl class="detail-list">
    <dt>State</dt>
    <dd>
      {stateTitle(resource.retained_settlement?.state ?? 'unavailable')}
    </dd>
    <dt>Expiry</dt>
    <dd>
      {resource.expires_at ? formatDate(resource.expires_at) : 'Provider managed'}
    </dd>
  </dl>
  {#if resource.retained_settlement?.last_error}<Callout tone="warning">
      Missing evidence: {resource.retained_settlement.last_error}
    </Callout>{/if}
  {#if canReconcile}
    <InputField
      label="Upstream resource hint (optional)"
      error={controlAction.fieldErrors.hint}
      class="mono"
      bind:value={hint}
      maxlength={512}
      disabled={busy}
    />
    <Button busy={controlAction.key === 'reconcile'} onclick={reconcile} disabled={busy}>Reconcile</Button>
  {/if}
  {#if canEvidence}
    <form onsubmit={submitEvidence}>
      <Button busy={false} onclick={draftEvidence} disabled={busy}>Prepare usage evidence</Button>
      <TextareaField
        label="Verified usage evidence"
        error={controlAction.fieldErrors.evidence}
        class="mono"
        bind:value={evidence}
        rows={15}
        spellcheck="false"
        disabled={busy}
        required
      />
      <p class="section-help">UTC interval and SHA-256 evidence digest. Omit unknown quantities.</p>
      <Button
        variant="primary"
        type="submit"
        busy={controlAction.key === 'evidence'}
        disabled={busy || !evidence.trim()}
      >
        Record evidence
      </Button>
    </form>
  {/if}
  <FormErrorSummary message={controlAction.error} />
</section>

<style>
  h2 code {
    overflow-wrap: anywhere;
  }

  form {
    display: grid;
    gap: var(--space);
    padding-top: var(--space);
    border-top: 1px solid var(--border-hairline);
  }
</style>
