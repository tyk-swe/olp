<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import { personOptions } from '#lib/domain/users/personOptions.js';
  import { confirmAction } from '#lib/components/confirm.js';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import QueryView from '#lib/components/QueryView.svelte';
  import ApiKeyTable from './ApiKeyTable.svelte';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  const services = useServiceCapabilities();
  import { apiKeyKeys } from '#lib/domain/api-keys/apiKeyKeys.js';
  import { overviewKeys } from '#lib/features/overview/index.js';

  import { goto } from '$app/navigation';
  import { page } from '$app/state';
  import { resolve } from '$app/paths';
  import {
    createQuery,
    keepPreviousData,
    useQueryClient
  } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import {
    cursorPaginationProps,
    resetCursor
  } from '#lib/listing/pagination.js';

  import {
    getApiKeyPauseRollout,
    pauseApiKey,
    resumeApiKey,
    revokeApiKey,
    rotateApiKey,
    type ApiKeySecret
  } from '#lib/features/access/api-keys/api.js';
  import { listApiKeyPage, type ApiKey } from '#lib/domain/api-keys/api.js';
  import SecretDialog from '#lib/components/SecretDialog.svelte';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import type { ApiKeyListState } from '#lib/features/access/api-keys/apiKeyListState.js';

  const rotateMutation = useMutation();
  const pauseMutation = useMutation();
  const resumeMutation = useMutation();
  const revokeMutation = useMutation();
  const busy = $derived(
    rotateMutation.busy ||
      pauseMutation.busy ||
      resumeMutation.busy ||
      revokeMutation.busy
  );
  const busyKey = $derived(
    rotateMutation.key ||
      pauseMutation.key ||
      resumeMutation.key ||
      revokeMutation.key
  );
  const tableError = $derived(
    pauseMutation.error || resumeMutation.error || revokeMutation.error
  );

  let {
    listState = $bindable(),
    canManage,
    onSecret
  }: {
    listState: ApiKeyListState;
    canManage: boolean;
    onSecret: (secret: ApiKeySecret, key: ApiKey) => void;
  } = $props();

  const queryClient = useQueryClient();
  let rotating = $state<ApiKey | null>(null);
  let overlapSeconds = $state('0');
  let rotationAttempted = $state(false);
  let pauseSavedFor = $state('');
  usePrincipalLifetime(() => {
    rotating = null;
    overlapSeconds = '0';
    rotationAttempted = false;
    pauseSavedFor = '';
  });
  const pauseRollout = createQuery(() => ({
    queryKey: apiKeyKeys.pauseRollout(pauseSavedFor),
    queryFn: ({ signal }) => getApiKeyPauseRollout(pauseSavedFor, signal),
    enabled: Boolean(pauseSavedFor),
    refetchInterval: (query) =>
      query.state.status === 'error' || query.state.data?.enforced
        ? false
        : 5000
  }));
  const createdBy = $derived(
    page.url.searchParams.get('created_by')?.trim().toLowerCase() || undefined
  );
  let issuer = $state('');
  const cursor = $derived(
    listState.createdBy === createdBy ? listState.cursor : undefined
  );
  $effect(() => {
    issuer = createdBy ?? '';
    if (listState.createdBy !== createdBy) {
      resetCursor(listState);
      listState.createdBy = createdBy;
    }
  });
  const keys = createQuery(() => ({
    queryKey: apiKeyKeys.page(cursor, createdBy),
    queryFn: ({ signal }) => listApiKeyPage(cursor, signal, createdBy),
    placeholderData: keepPreviousData
  }));

  async function filterIssuer(value: string) {
    const url = new URL(page.url.href);
    const id = value.trim().toLowerCase();
    if (id) url.searchParams.set('created_by', id);
    else url.searchParams.delete('created_by');
    const target = url.search
      ? resolve(`keys?${url.searchParams}${url.hash}`)
      : url.hash
        ? resolve(`keys#${url.hash.slice(1)}`)
        : resolve('keys');

    await goto(target, { reset: false });
  }

  function openRotation(key: ApiKey) {
    rotating = key;
    overlapSeconds = '0';
    rotationAttempted = false;
    rotateMutation.reset();
  }

  async function rotate(key: ApiKey) {
    if (busy) return;
    if (!/^\d+$/.test(overlapSeconds) || Number(overlapSeconds) > 86400) {
      rotateMutation.check(
        formProblem(
          'Overlap must be a whole number of seconds from 0 to 86400.'
        )
      );
      return;
    }
    rotationAttempted = true;
    await rotateMutation.submit(
      { key, seconds: Number(overlapSeconds) },
      (input, requestId) => rotateApiKey(input.key, input.seconds, requestId),
      async (replacement) => {
        rotating = null;
        onSecret(replacement, key);
        await queryClient.invalidateQueries({ queryKey: apiKeyKeys.root });
      },
      { key: `rotate-${key.id}` }
    );
  }

  async function pause(key: ApiKey) {
    if (busy) return;
    if (
      !(await confirmAction({
        title: `Pause ${key.name}?`,
        body: 'New requests using this key are refused once serving replicas pick up the change. Already admitted work is not canceled. Rotate or revoke a key you suspect is compromised instead.',
        confirmLabel: 'Pause key'
      }))
    )
      return;
    resumeMutation.dismiss();
    revokeMutation.dismiss();
    await pauseMutation.submit(
      { id: key.id, etag: key.etag },
      (input, requestId) => pauseApiKey(input, requestId),
      async () => {
        pauseSavedFor = key.id;
        await queryClient.invalidateQueries({ queryKey: apiKeyKeys.root });
        await queryClient.invalidateQueries({ queryKey: overviewKeys.root });
      },
      { key: `pause-${key.id}` }
    );
  }

  async function resume(key: ApiKey) {
    if (busy) return;
    pauseMutation.dismiss();
    revokeMutation.dismiss();
    await resumeMutation.submit(
      { id: key.id, etag: key.etag },
      (input, requestId) => resumeApiKey(input, requestId),
      async () => {
        if (pauseSavedFor === key.id) pauseSavedFor = '';
        await queryClient.invalidateQueries({ queryKey: apiKeyKeys.root });
        await queryClient.invalidateQueries({ queryKey: overviewKeys.root });
      },
      { key: `resume-${key.id}` }
    );
  }

  async function revoke(key: ApiKey) {
    if (busy) return;
    if (
      !(await confirmAction({
        title: `Revoke ${key.name}?`,
        body: 'Requests using this key start failing right away. You can’t undo this.',
        confirmLabel: 'Revoke key',
        danger: true
      }))
    )
      return;
    pauseMutation.dismiss();
    resumeMutation.dismiss();
    await revokeMutation.submit(
      { id: key.id, etag: key.etag },
      (input, requestId) => revokeApiKey(input, requestId),
      async () => {
        await queryClient.invalidateQueries({ queryKey: apiKeyKeys.root });
        await queryClient.invalidateQueries({ queryKey: overviewKeys.root });
      },
      { key: `revoke-${key.id}` }
    );
  }
</script>

<PageHeader
  title="API keys"
  description="Manage client access with scoped API keys, route permissions, and usage limits."
>
  {#snippet actions()}
    {#if canManage}<a class="button button-primary" href={resolve('keys/new')}>
        New API key
      </a>
    {/if}
  {/snippet}
</PageHeader>
{#if !services.limitsEnforced}<div class="key-notice">
    <Callout tone="info">
      Limit and budget policies are saved but not enforced yet.
    </Callout>
  </div>{/if}
{#if !canManage}
  <ReadOnlyNote>
    Your role can view API keys but not create, edit, rotate, or revoke them.
  </ReadOnlyNote>
{/if}
{#if tableError}<div class="key-notice">
    <Callout tone="danger">{tableError}</Callout>
  </div>{/if}
{#if pauseSavedFor}<p class="muted" role="status">
    {pauseRollout.data?.paused && pauseRollout.data.enforced
      ? 'Pause enforced across serving replicas'
      : 'Pause saved. Enforcement across replicas is not yet confirmed.'}
  </p>{/if}

<div class="filter-bar issuer-filter">
  <div class="form-field">
    <label for="key-issuer">Created by</label>
    <EntityPicker
      id="key-issuer"
      source={personOptions}
      bind:value={issuer}
      emptyLabel="Anyone"
      onchange={filterIssuer}
    />
  </div>
</div>

<QueryView
  query={keys}
  loading="Loading API keys…"
  failure={errorMessage(keys.error)}
  emptyWhen={!keys.isPlaceholderData &&
    !keys.data?.items.length &&
    listState.history.length === 0}
  updating={keys.isPlaceholderData}
>
  {#snippet empty()}
    <EmptyState
      title={createdBy ? 'No API keys created by this person' : 'No API keys'}
    >
      {createdBy
        ? 'Pick someone else or show every key.'
        : 'Create a scoped key for your clients.'}
      {#snippet action()}
        {#if createdBy}<button
            class="button button-secondary"
            type="button"
            onclick={() => filterIssuer('')}
          >
            Show all keys
          </button>{/if}
        {#if canManage && !createdBy}<a
            class="button button-primary"
            href={resolve('keys/new')}
          >
            Create first key
          </a>
        {/if}
      {/snippet}
    </EmptyState>
  {/snippet}
  <ApiKeyTable
    items={keys.data?.items ?? []}
    {canManage}
    limitsEnforced={services.limitsEnforced}
    gatewayAvailable={services.gatewayAvailable}
    busy={busy || keys.isPlaceholderData}
    refreshing={keys.isPlaceholderData}
    {busyKey}
    onRotate={openRotation}
    onPause={pause}
    onResume={resume}
    onRevoke={revoke}
  />
  <CursorPagination
    {...cursorPaginationProps(
      listState,
      keys.isPlaceholderData ? null : keys.data?.nextCursor
    )}
    label="API key pages"
  />
</QueryView>

{#if rotating}
  <SecretDialog
    title={`Rotate ${rotating.name}`}
    description="Generate a new secret and choose how long the previous secret remains valid. All versions share the key's current permissions, limits and budgets."
    onClose={() => {
      rotating = null;
    }}
  >
    {#snippet children(close)}
      <form
        class="rotation"
        onsubmit={(event) => {
          event.preventDefault();
          if (rotating) void rotate(rotating);
        }}
      >
        <div class="form-field">
          <label for="rotation-overlap">
            Previous-secret overlap (seconds)
          </label><input
            id="rotation-overlap"
            data-autofocus
            inputmode="numeric"
            bind:value={overlapSeconds}
            disabled={busy || rotationAttempted}
            aria-describedby="rotation-overlap-help"
          /><small id="rotation-overlap-help">
            0 ends all previous overlaps when gateways refresh. A positive value
            allows up to 24 hours, bounded by key expiry. Existing overlap
            deadlines stay unchanged.
          </small>
        </div>
        {#if rotateMutation.error}<Callout tone="danger">
            {rotateMutation.error} Retry uses the same request and overlap to recover
            its result. Close this dialog to start a new rotation.
          </Callout>{/if}
        <div class="form-actions">
          <button
            class="button button-secondary"
            type="button"
            onclick={close}
            disabled={busy}
          >
            Cancel
          </button><button
            class="button button-primary"
            type="submit"
            disabled={busy}
            aria-busy={rotateMutation.busy}
          >
            Rotate key
          </button>
        </div>
      </form>
    {/snippet}
  </SecretDialog>
{/if}

<style>
  .key-notice {
    margin-top: 1rem;
  }

  .issuer-filter .form-field {
    width: min(18rem, 100%);
  }

  .rotation {
    display: grid;
    gap: var(--space);
  }

  .rotation .form-actions {
    justify-content: flex-end;
  }
</style>
