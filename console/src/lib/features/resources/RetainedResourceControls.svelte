<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    requestRetainedReconciliation,
    submitRetainedEvidence,
    type ProviderResource
  } from './api';
  import { draftRetainedEvidence } from './lifecycle';
  import {
    evidenceServerFields,
    reconciliationServerFields,
    validateEvidence,
    type RetainedField
  } from './retainedDraft';

  let {
    resource,
    stale = false,
    changed
  }: {
    resource: ProviderResource;
    stale?: boolean;
    changed: () => void;
  } = $props();
  const access = useRole();
  const canReconcile = $derived(
    access.allows('POST /api/v1/provider-resources/{id}/reconcile')
  );
  const canEvidence = $derived(
    access.allows('POST /api/v1/provider-resources/{id}/usage-evidence')
  );
  let hint = $state('');
  let evidence = $state('');
  const controlAction = useAction<RetainedField>();
  let section = $state<HTMLElement>();
  const busy = $derived(controlAction.busy || stale);

  usePrincipalLifetime(() => {
    evidence = '';
    hint = '';
  });

  function draftEvidence() {
    evidence = draftRetainedEvidence(resource);
    controlAction.reset();
  }

  async function focusProblem() {
    if (section) await focusFormError(section);
  }

  async function reconcile() {
    if (busy || !canReconcile) return;
    const selectedId = resource.id;
    const scheduled = await controlAction.run(
      () => requestRetainedReconciliation(selectedId, hint),
      () => {
        if (resource.id !== selectedId) return;
        notify(
          'Reconciliation scheduled. Refresh to inspect settlement progress.'
        );
        changed();
      },
      {
        key: 'reconcile',
        failure: (error) =>
          resource.id === selectedId
            ? errorMessage(error, 'Reconciliation could not be scheduled.')
            : '',
        serverFields: reconciliationServerFields
      }
    );
    if (!scheduled) await focusProblem();
  }

  async function submitEvidence(event: SubmitEvent) {
    event.preventDefault();
    if (busy || !canEvidence) return;
    const checked = validateEvidence(evidence);
    if (!controlAction.check(checked)) return focusProblem();
    const selectedId = resource.id;
    const recorded = await controlAction.run(
      () => submitRetainedEvidence(selectedId, checked.value),
      (result) => {
        if (resource.id !== selectedId) return;
        notify(
          `Usage evidence recorded. Settlement ${result.settlement_status ?? 'pending'}.`
        );
        changed();
      },
      {
        key: 'evidence',
        failure: (error) =>
          resource.id === selectedId
            ? errorMessage(error, 'Usage evidence could not be recorded.')
            : '',
        serverFields: evidenceServerFields
      }
    );
    if (!recorded) await focusProblem();
  }
</script>

<section
  bind:this={section}
  class="card stack-card"
  aria-label="Retained resource settlement controls"
>
  <h2>Settlement · <code>{resource.id}</code></h2>
  <dl class="detail-list">
    <dt>State</dt>
    <dd>
      {stateTitle(resource.retained_settlement?.state ?? 'unavailable')}
    </dd>
    <dt>Expiry</dt>
    <dd>
      {resource.expires_at
        ? formatDate(resource.expires_at)
        : 'Provider managed'}
    </dd>
  </dl>
  {#if resource.retained_settlement?.last_error}<Callout tone="warning">
      Missing evidence: {resource.retained_settlement.last_error}
    </Callout>{/if}
  {#if canReconcile}
    <FormField
      label="Upstream resource hint (optional)"
      error={controlAction.fieldErrors.hint}
    >
      {#snippet control(attributes)}
        <input
          {...attributes}
          class="mono"
          bind:value={hint}
          maxlength="512"
          disabled={busy}
        />
      {/snippet}
    </FormField>
    <p class="section-help">
      A hint is verified against the original submission before a resource can
      be adopted.
    </p>
    <button
      class="button button-secondary"
      type="button"
      onclick={reconcile}
      disabled={busy}
    >
      Reconcile
    </button>
  {/if}
  {#if canEvidence}
    <form onsubmit={submitEvidence}>
      <button
        class="button button-secondary"
        type="button"
        onclick={draftEvidence}
        disabled={busy}
      >
        Prepare usage evidence
      </button>
      <FormField
        label="Verified usage evidence"
        error={controlAction.fieldErrors.evidence}
      >
        {#snippet control(attributes)}
          <textarea
            {...attributes}
            class="mono"
            bind:value={evidence}
            rows="15"
            spellcheck="false"
            disabled={busy}
            required></textarea>
        {/snippet}
      </FormField>
      <p class="section-help">
        Use UTC interval boundaries and an evidence SHA-256 digest. Enter
        verified quantities only; omitted quantities remain unknown. Terminal
        evidence closes liability only after verified remote termination and
        complete coverage.
      </p>
      <button
        class="button button-primary"
        type="submit"
        disabled={busy || !evidence.trim()}
      >
        Record evidence
      </button>
    </form>
  {/if}
  {#if controlAction.error}<p
      class="inline-problem"
      role="alert"
      tabindex="-1"
      data-error-summary
    >
      {controlAction.error}
    </p>{/if}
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
