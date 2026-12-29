<script lang="ts">
  import { tick } from 'svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { hasChanges } from '#lib/editing/unsavedChanges.js';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { listIssuers, saveIssuer, issuerInput, type Issuer, type IssuerWrite } from './api';
  import { issuerDraft, validateIssuer, type IssuerField } from './issuerDraft';
  import IssuerFields from './IssuerFields.svelte';
  import { workloadIssuerKeys } from './api';
  import Callout from '#lib/components/Callout.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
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
  let baseline = $state.raw(issuerDraft());
  let pending = $state<IssuerWrite>();
  let formEl = $state<HTMLFormElement>();
  const dirty = $derived(hasChanges(baseline, $state.snapshot(draft)));
  const saveWrite = useMutation<IssuerField>();
  const disableWrite = useMutation();
  const busy = $derived(saveWrite.busy || disableWrite.busy);
  const pageError = $derived(saveWrite.error || disableWrite.error);
  function open(value?: Issuer) {
    editing = value;
    draft = issuerDraft(value);
    baseline = issuerDraft(value);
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
  async function editConfiguration() {
    pending = undefined;
    saveWrite.reset();
    await tick();
    formEl
      ?.querySelector<HTMLElement>('input:not([disabled]):not([readonly]), textarea:not([disabled]):not([readonly])')
      ?.focus();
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
        await client.invalidateQueries({ queryKey: workloadIssuerKeys.root }, { throwOnError: true });
      },
      {
        failure: (cause, stage) =>
          (stage === 'accept' ? 'Issuer saved, but refreshing the view failed: ' : '') +
          (cause instanceof Error ? cause.message : 'Unable to save the workload issuer.')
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
      (attempt, attemptId) => saveIssuer(attempt.input, attemptId, attempt.current),
      async (saved) => {
        if (editing?.id === value.id) open(saved);
        notify('Issuer disabled');
        await client.invalidateQueries({ queryKey: workloadIssuerKeys.root }, { throwOnError: true });
      },
      {
        key: value.id,
        failure: (cause, stage) =>
          (stage === 'accept' ? 'Issuer disabled, but refreshing the view failed: ' : '') +
          (cause instanceof Error ? cause.message : 'Unable to disable the issuer.')
      }
    );
  }
</script>

{#if editable}
  <div class="toolbar">
    <div class="page-actions">
      <Button variant="primary" type="submit" busy={false} disabled={busy} onclick={() => open()}>New issuer</Button>
    </div>
  </div>
{/if}
{#if pageError && !opened}<div class="problem">
    <Callout tone="danger">{pageError}</Callout>
  </div>{/if}
<QueryTable
  {query}
  rows={query.data}
  key={(value) => value.id}
  label="Workload issuers"
  loading="Loading issuers…"
  errorTitle="Issuers could not be loaded"
  failure="Check your connection and try again."
  busy={false}
  emptyTitle="No workload issuers yet"
  emptyText="Add an OIDC workload issuer so short-lived service tokens can authenticate without static keys."
  columns={['Name', 'Issuer URL', 'Status', { label: 'Actions', hidden: true }]}
>
  {#snippet emptyAction()}
    {#if editable}
      <Button variant="primary" busy={false} disabled={busy} onclick={() => open()}>New issuer</Button>
    {/if}
  {/snippet}
  {#snippet row(value)}
    <td><strong>{value.name}</strong></td>
    <td><code class="issuer">{value.issuer}</code></td>
    <td>
      <StatusBadge label={value.enabled ? 'Enabled' : 'Disabled'} tone={value.enabled ? 'success' : 'neutral'} />
    </td>
    <td>
      <div class="row-actions">
        <Button small busy={false} disabled={busy} onclick={() => open(value)} aria-label={`Edit ${value.name}`}>
          {editable ? 'Edit' : 'View'}
        </Button>{#if editable && value.enabled}<Button
            variant="danger"
            small
            busy={disableWrite.key === value.id}
            disabled={busy}
            onclick={() => disable(value)}
            aria-label={`Disable ${value.name}`}
          >
            Disable
          </Button>{/if}
      </div>
    </td>
  {/snippet}
</QueryTable>
{#if opened}
  <FormDialog
    title={editing ? `Edit ${editing.name}` : 'New workload issuer'}
    placement="side"
    size="wide"
    {dirty}
    {busy}
    onClose={() => {
      opened = false;
      pending = undefined;
    }}
  >
    {#snippet children(close)}
      <form bind:this={formEl} novalidate onsubmit={submit}>
        <IssuerFields
          bind:draft
          existing={Boolean(editing)}
          disabled={!editable || busy || Boolean(pending)}
          errors={saveWrite.fieldErrors}
        />
        {#if pending}<Callout>
            The submitted configuration is locked for a safe retry. Retry the same request or unlock the fields to edit.
          </Callout>{/if}
        <FormErrorSummary message={saveWrite.error} />
        <FormActions
          submit={pending ? 'Retry save' : 'Save workload issuer'}
          busyLabel="Saving…"
          busy={saveWrite.busy}
          disabled={disableWrite.busy || !editable}
        >
          {#if pending}
            <Button busy={false} disabled={busy} onclick={() => void editConfiguration()}>Edit configuration</Button>
          {/if}
          <Button disabled={busy} onclick={close}>Close editor</Button>
        </FormActions>
      </form>
    {/snippet}
  </FormDialog>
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
</style>
