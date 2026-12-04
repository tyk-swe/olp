<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import QueryView from '#lib/components/QueryView.svelte';
  import {
    listIssuers,
    saveIssuer,
    issuerInput,
    type Issuer,
    type IssuerWrite
  } from './api';
  import { issuerDraft, validateIssuer, type IssuerField } from './issuerDraft';
  import IssuerFields from './IssuerFields.svelte';
  import { workloadIssuerKeys } from './workloadIssuerKeys';
  import Callout from '#lib/components/Callout.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';

  const access = useRole();
  const client = useQueryClient();
  const query = createQuery(() => ({
    queryKey: workloadIssuerKeys.root,
    queryFn: ({ signal }) => listIssuers(signal),
    enabled: access.allows('GET /api/v1/workload-issuers')
  }));
  const editable = $derived(access.allows('POST /api/v1/workload-issuers'));
  let editing = $state<Issuer>();
  let opened = $state(false);
  let draft = $state(issuerDraft());
  let pending = $state<IssuerWrite>();
  const saveWrite = useMutation<IssuerField>();
  const disableWrite = useMutation();
  const busy = $derived(saveWrite.busy || disableWrite.busy);
  const pageError = $derived(saveWrite.error || disableWrite.error);
  usePrincipalLifetime(() => {
    editing = pending = undefined;
    opened = false;
    draft = issuerDraft();
  });
  function open(value?: Issuer) {
    editing = value;
    draft = issuerDraft(value);
    pending = undefined;
    saveWrite.reset();
    disableWrite.dismiss();
    opened = true;
  }
  function lock() {
    const checked = validateIssuer(draft);
    if (!saveWrite.check(checked)) return;
    pending = checked.value;
    return checked.value;
  }
  async function submit(event: SubmitEvent) {
    event.preventDefault();
    if (busy || !editable) return;
    const form = event.currentTarget as HTMLFormElement;
    const submitted = pending ?? lock();
    if (!submitted) return focusFormError(form);
    disableWrite.dismiss();
    const accepted = await saveWrite.submit(
      submitted,
      (input, requestId) => saveIssuer(input, requestId, editing),
      async () => {
        opened = false;
        notify(editing ? 'Workload issuer saved' : 'Workload issuer added');
        await client.invalidateQueries(
          { queryKey: workloadIssuerKeys.root },
          { throwOnError: true }
        );
      },
      {
        failure: (cause, stage) =>
          (stage === 'accept'
            ? 'Issuer saved, but refreshing the view failed: '
            : '') +
          (cause instanceof Error
            ? cause.message
            : 'Unable to save the workload issuer.')
      }
    );
    if (!accepted && opened) await focusFormError(form);
  }
  async function disable(value: Issuer) {
    if (busy) return;
    if (
      !(await confirmAction({
        title: `Disable ${value.name}?`,
        body: 'Workloads signing in through this issuer stop being accepted at the next refresh.',
        confirmLabel: 'Disable issuer',
        danger: true
      }))
    )
      return;
    saveWrite.dismiss();
    await disableWrite.submit(
      { input: { ...issuerInput(value), enabled: false }, current: value },
      (attempt, attemptId) =>
        saveIssuer(attempt.input, attemptId, attempt.current),
      async (saved) => {
        if (editing?.id === value.id) open(saved);
        notify('Issuer disabled');
        await client.invalidateQueries(
          { queryKey: workloadIssuerKeys.root },
          { throwOnError: true }
        );
      },
      {
        failure: (cause, stage) =>
          (stage === 'accept'
            ? 'Issuer disabled, but refreshing the view failed: '
            : '') +
          (cause instanceof Error
            ? cause.message
            : 'Unable to disable the issuer.')
      }
    );
  }
</script>

<PageTitle title="Workload identity" />
<div class="toolbar">
  <p class="lede">
    Let workloads sign in with short-lived tokens from an issuer you trust, such
    as a cloud or CI identity provider. No shared secret is handed out.
  </p>
  {#if editable}<div class="page-actions">
      <button
        class="button button-primary"
        disabled={busy}
        onclick={() => open()}
      >
        New issuer
      </button>
    </div>{/if}
</div>
{#if pageError && !opened}<div class="problem">
    <Callout tone="danger">{pageError}</Callout>
  </div>{/if}
<QueryView
  {query}
  loading="Loading issuers…"
  errorTitle="Issuers could not be loaded"
  failure="Check your connection and try again."
  emptyWhen={(query.data ?? []).length === 0}
>
  {#snippet empty()}<EmptyState title="No workload issuers yet">
      Add an issuer to let workloads authenticate without an API key.
    </EmptyState>{/snippet}
  <ScrollTable label="Workload issuers">
    <table class="data-table">
      <thead>
        <tr>
          <th scope="col">Name</th><th scope="col">Issuer URL</th><th
            scope="col"
          >
            Status
          </th><th scope="col"><span class="sr-only">Actions</span></th>
        </tr>
      </thead>
      <tbody>
        {#each query.data ?? [] as value (value.id)}
          <tr>
            <td><strong>{value.name}</strong></td>
            <td><code class="issuer">{value.issuer}</code></td>
            <td>
              <StatusBadge
                label={value.enabled ? 'Enabled' : 'Disabled'}
                tone={value.enabled ? 'success' : 'neutral'}
              />
            </td>
            <td>
              <div class="row-actions">
                <button
                  class="button button-secondary button-sm"
                  type="button"
                  disabled={busy}
                  onclick={() => open(value)}
                  aria-label={`Edit ${value.name}`}
                >
                  {editable ? 'Edit' : 'View'}
                </button>{#if editable && value.enabled}<button
                    class="button button-danger button-sm"
                    type="button"
                    disabled={busy}
                    onclick={() => disable(value)}
                    aria-label={`Disable ${value.name}`}
                  >
                    Disable
                  </button>{/if}
              </div>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </ScrollTable>
</QueryView>
{#if opened}
  <Dialog
    title={editing ? `Edit ${editing.name}` : 'New workload issuer'}
    placement="side"
    size="wide"
    onClose={() => {
      opened = false;
      pending = undefined;
    }}
  >
    <form onsubmit={submit}>
      <IssuerFields
        bind:draft
        existing={Boolean(editing)}
        disabled={!editable || busy || Boolean(pending)}
        errors={saveWrite.fieldErrors}
      />
      {#if pending}<Callout>
          The submitted configuration is locked for a safe retry. Reopen the
          issuer to change it.
        </Callout>{/if}
      {#if saveWrite.error}<p
          class="inline-problem"
          role="alert"
          tabindex="-1"
          data-error-summary
        >
          {saveWrite.error}
        </p>{/if}
      <div class="form-actions">
        <button
          class="button button-primary"
          disabled={busy || !editable}
          aria-busy={saveWrite.busy}
        >
          {saveWrite.busy
            ? 'Saving…'
            : pending
              ? 'Retry save'
              : 'Save workload issuer'}
        </button><button
          type="button"
          class="button button-secondary"
          disabled={busy}
          onclick={() => {
            opened = false;
            pending = undefined;
          }}
        >
          Close editor
        </button>
      </div>
    </form>
  </Dialog>
{/if}

<style>
  .problem {
    margin-top: var(--space);
  }

  form {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: var(--space);
  }

  .issuer {
    overflow-wrap: anywhere;
  }

  .row-actions {
    display: flex;
    flex-wrap: wrap;
    justify-content: flex-end;
    gap: var(--space-tight);
  }
</style>
