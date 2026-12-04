<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';

  import { useRole } from '#lib/session/useRole.svelte.js';
  import CredentialSlotForm from './CredentialSlotForm.svelte';
  import {
    newCredentialSlot,
    slotServerFields,
    validateSlotReference,
    type SlotField
  } from './credentialSlotDraft';
  import {
    createQuery,
    keepPreviousData,
    useQueryClient
  } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import {
    type Provider,
    listCredentialSlots,
    type CredentialSlot as Slot
  } from '#lib/domain/providers/api.js';
  import CredentialSlotRow from './CredentialSlotRow.svelte';
  import GrantEnrollmentPanel from './GrantEnrollmentPanel.svelte';
  import {
    deleteCredentialSlot,
    putCredentialSlot,
    validateCredentialSlot
  } from './credentials';
  import { GrantEnrollmentState } from './grantEnrollment.svelte';
  import { parseManualModelNames } from './modelNames';
  import { providerKeys } from '#lib/domain/providers/providerKeys.js';

  const saveMutation = useMutation<SlotField>();
  const validateAction = useAction();
  let {
    provider,
    canManage,
    grant = false,
    onChanged
  }: {
    provider: Provider;
    canManage: boolean;
    /** Set when a grant authenticates the provider: its slots' credential
     * versions come from grant enrollment, never a pasted credential. */
    grant?: boolean;
    onChanged: () => void | Promise<void>;
  } = $props();
  const queryClient = useQueryClient();

  let section = $state<HTMLElement>();
  const grantAction = useAction();
  const access = useRole();
  const grantPrincipal = access.user?.id;
  const grantState = new GrantEnrollmentState({
    allowed: () => canManage && access.user?.id === grantPrincipal,
    error: (message) => {
      if (message) grantAction.check(formProblem(message));
      else grantAction.dismiss();
    },
    completed: async (completion, { isCurrent }) => {
      notify(
        `${enrollmentSlot}: grant enrolled for ${completion.principal} as credential version ${completion.credential_version}, pending activation. Validate its access, then test and activate the provider.`
      );
      await queryClient.invalidateQueries(
        {
          queryKey: providerKeys.credentials(provider.id)
        },
        { throwOnError: true }
      );
      if (!isCurrent()) return;
      await onChanged();
      if (isCurrent()) await pool.refetch();
    }
  });
  const enrollment = $derived(grantState.enrollment);
  const busy = $derived(
    saveMutation.busy
      ? 'save'
      : validateAction.busy
        ? validateAction.key
        : grantState.busy
  );
  let enrollmentSlot = $state('');
  let editing = $state<Slot | null>(null);
  let editingEtag = $state('');
  let secret = $state('');
  let useExternal = $state(false);
  let externalValue = $state('');
  let models = $state('');
  let routes = $state('');
  let keys = $state('');
  usePrincipalLifetime(() => {
    clearDraft();
  });
  const pool = createQuery(() => ({
    queryKey: providerKeys.slots(provider.id, provider.etag),
    queryFn: ({ signal }) => listCredentialSlots(provider.id, signal),
    placeholderData: keepPreviousData
  }));
  const refreshing = $derived(pool.isPlaceholderData);
  function clearDraft() {
    saveMutation.reset();
    secret = externalValue = editingEtag = '';
    models = routes = keys = '';
    useExternal = false;
    editing = null;
  }
  function cancelEdit() {
    if (!busy) clearDraft();
  }
  function edit(slot?: Slot) {
    if (!canManage || busy) return;
    clearDraft();
    editingEtag = pool.data?.etag ?? '';
    editing = slot ? { ...slot } : newCredentialSlot();
    secret = '';
    useExternal = false;
    externalValue = '';
    models = slot?.allowed_models?.join('\n') ?? '';
    routes = slot?.allowed_routes?.join(', ') ?? '';
    keys = slot?.allowed_api_keys?.join(', ') ?? '';
  }
  async function focusProblem() {
    if (section) await focusFormError(section);
  }
  async function save(event: SubmitEvent) {
    event.preventDefault();
    if (!canManage || busy || !editing || !editingEtag) return;
    grantAction.dismiss();
    const reference = validateSlotReference(useExternal, externalValue);
    if (!saveMutation.check(reference)) return focusProblem();
    const input = [
      provider.id,
      editingEtag,
      {
        slot: {
          ...editing,
          // A write that names no credential version keeps the slot's.
          // Naming it would bind it again, which OLP refuses once it is
          // revoked or its grant lapsed.
          credential_version_id: null,
          allowed_models: models.split('\n').filter(Boolean),
          allowed_routes: parseManualModelNames(routes),
          allowed_api_keys: parseManualModelNames(keys)
        },
        credential: useExternal ? null : secret || null,
        ...(reference.value ? { credential_reference: reference.value } : {})
      }
    ] as const;
    const accepted = await saveMutation.submit(
      input,
      (payload, requestId) => putCredentialSlot(...payload, requestId),
      async (_value, current) => {
        clearDraft();
        notify(
          'Credential staged. Validate its model access, then test and activate the completed provider draft.'
        );
        await onChanged();
        if (!current()) return;
        await pool.refetch({ throwOnError: true });
      },
      {
        key: 'save',
        failure: (e, stage) =>
          stage === 'accept'
            ? `Credential staged, but refreshing failed. ${errorMessage(e)}`
            : errorMessage(e),
        serverFields: slotServerFields(grant, useExternal)
      }
    );
    if (!accepted) await focusProblem();
  }
  async function enroll(slot: Slot) {
    if (!canManage || busy || slot.id == null) return;
    grantAction.dismiss();
    enrollmentSlot = slot.name;
    clearDraft();
    await grantState.start(provider, slot.id);
  }
  async function validate(slot: Slot) {
    if (!canManage || busy || !pool.data || slot.id == null) return;
    const slotId = slot.id;
    const etag = pool.data.etag;
    grantAction.dismiss();
    await validateAction.run(
      () => validateCredentialSlot(provider.id, slotId, etag),
      async () => {
        notify(`${slot.name}: model access validated.`);
        await pool.refetch({ throwOnError: true });
      },
      { key: slotId, failure: (e) => errorMessage(e) }
    );
  }
</script>

<section
  bind:this={section}
  class="card pool"
  aria-labelledby="credential-pool-heading"
>
  <div class="intro">
    <h2 id="credential-pool-heading">Credential pool</h2>
    <p class="section-help">
      {#if grant}
        All slots use one upstream account, and re-enrolling with it rotates the
        credential while another account changes the provider's serving
        identity. Pool other accounts through other providers on a route.
      {:else}
        Use several accounts or keys on this connection.
      {/if}
      Lower priorities are tried first, and weights split requests within a priority.
    </p>
  </div>
  {#if saveMutation.error || validateAction.error || grantAction.error}<p
      class="inline-problem"
      role="alert"
      tabindex="-1"
      data-error-summary
    >
      {saveMutation.error || validateAction.error || grantAction.error}
    </p>{/if}
  {#if pool.isError}
    <Callout tone="danger">
      Credentials could not be loaded.
      {#snippet actions()}<button
          class="button button-secondary button-sm"
          type="button"
          onclick={() => pool.refetch()}
        >
          Retry
        </button>{/snippet}
    </Callout>
  {/if}
  {#if pool.isPending}
    <Skeleton label="Loading credentials…" rows={2} />
  {/if}
  {#if pool.data?.connection_usage}<p class="section-help">
      Connection usage this minute: {pool.data.connection_usage
        .requests_this_minute} requests · {pool.data.connection_usage
        .tokens_this_minute} tokens · {pool.data.connection_usage
        .concurrent_requests} concurrent requests.
    </p>{/if}
  {#each Object.entries(pool.data?.shared_group_usage ?? {}) as [group, usage] (group)}<p
      class="section-help"
    >
      Shared token quota {group} this minute: {usage.tokens_this_minute} / {usage.tokens_per_minute}
      tokens across every member connection.
    </p>{/each}
  <ul aria-busy={refreshing}>
    {#each pool.data?.items ?? [] as slot (slot.id)}
      <CredentialSlotRow
        {slot}
        health={slot.id == null ? undefined : pool.data?.health?.[slot.id]}
        {grant}
        {canManage}
        busy={refreshing ? 'refresh' : busy}
        enrolling={Boolean(enrollment)}
        onEdit={() => edit(slot)}
        onEnroll={() => enroll(slot)}
        onValidate={() => validate(slot)}
      >
        {#snippet removal()}
          {#if slot.id && pool.data && access.allows('DELETE /api/v1/providers/{provider_id}/credential-slots/{slot_id}')}<ConfirmAction
              small
              danger
              label="Delete slot"
              description={`Remove ${slot.name} from the provider credential pool`}
              identity={`${slot.id}:${pool.data.etag}`}
              disabled={Boolean(busy) || refreshing}
              run={(requestId) =>
                deleteCredentialSlot(
                  provider.id,
                  slot.id ?? '',
                  pool.data?.etag ?? '',
                  requestId
                )}
              done={async () => {
                await onChanged();
                await pool.refetch();
              }}
            />{/if}
        {/snippet}
      </CredentialSlotRow>
    {/each}
  </ul>
  {#if enrollment}<GrantEnrollmentPanel
      profileId={provider.configuration.profile_id}
      {enrollment}
      bind:input={grantState.input}
      {busy}
      onContinue={() => grantState.continue()}
      onPoll={() => grantState.poll()}
      onCancel={() => grantState.cancel()}
    />{/if}
  {#if canManage && !editing}<button
      class="button button-secondary add"
      type="button"
      disabled={!pool.data || pool.isFetching || Boolean(busy)}
      onclick={() => edit()}
    >
      Add credential
    </button>{/if}
  {#if editing}
    <CredentialSlotForm
      {canManage}
      bind:slot={editing}
      {grant}
      bind:secret
      bind:useExternal
      bind:externalValue
      bind:models
      bind:routes
      bind:keys
      errors={saveMutation.fieldErrors}
      busy={Boolean(busy)}
      onSubmit={save}
      onCancel={cancelEdit}
    />
  {/if}
</section>

<style>
  .pool,
  .intro {
    display: grid;
    gap: var(--space);
  }

  .pool {
    margin-top: var(--space);
    padding: var(--pad-card);
  }

  .intro {
    gap: var(--space-tight);
  }

  .add {
    justify-self: start;
  }

  .pool > :global(.grant) {
    padding: var(--space) 0 0;
    border: 0;
    border-top: 1px solid var(--border-hairline);
    border-radius: 0;
    background: transparent;
  }
</style>
