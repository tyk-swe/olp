<script lang="ts">
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import { personOptions } from '#lib/domain/users/queries.js';
  import { confirmAction } from '#lib/components/confirm.js';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import SelectField from '#lib/components/SelectField.svelte';
  import { validateOverlap } from './keyValidation';
  import QueryView from '#lib/components/QueryView.svelte';
  import ApiKeyTable from './ApiKeyTable.svelte';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  const services = useServiceCapabilities();
  import { apiKeyKeys } from '#lib/domain/api-keys/api.js';
  import { overviewKeys } from '#lib/features/overview/api.js';

  import { goto } from '$app/navigation';
  import { page } from '$app/state';
  import { resolve } from '$app/paths';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { cursorPaginationProps, resetCursor } from '#lib/listing/pagination.js';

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
  import type { ApiKeyListState } from '#lib/features/access/api-keys/apiKeyListState.js';

  const rotateMutation = useMutation<'overlap'>();
  const overlapOptions = [
    { value: '0', label: 'No overlap (immediate)' },
    { value: '3600', label: '1 hour' },
    { value: '86400', label: '24 hours' },
    { value: 'custom', label: 'Custom' }
  ] as const;
  const pauseMutation = useMutation();
  const resumeMutation = useMutation();
  const revokeMutation = useMutation();
  const busy = $derived(rotateMutation.busy || pauseMutation.busy || resumeMutation.busy || revokeMutation.busy);
  const busyKey = $derived(rotateMutation.key || pauseMutation.key || resumeMutation.key || revokeMutation.key);
  const tableError = $derived(pauseMutation.error || resumeMutation.error || revokeMutation.error);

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
  let preset = $state<(typeof overlapOptions)[number]['value']>('0');
  let overlapSeconds = $state('');
  let pauseSavedFor = $state('');
  const pauseRollout = createQuery(() => ({
    queryKey: apiKeyKeys.pauseRollout(pauseSavedFor),
    queryFn: ({ signal }) => getApiKeyPauseRollout(pauseSavedFor, signal),
    enabled: Boolean(pauseSavedFor),
    refetchInterval: (query) => (query.state.status === 'error' || query.state.data?.enforced ? false : 5000)
  }));
  const createdBy = $derived(page.url.searchParams.get('created_by')?.trim().toLowerCase() || undefined);
  let issuer = $state('');
  const cursor = $derived(listState.createdBy === createdBy ? listState.cursor : undefined);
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
    preset = '0';
    overlapSeconds = '';
    rotateMutation.reset();
  }

  async function rotate(key: ApiKey) {
    if (busy) return;
    const overlap = validateOverlap(preset === 'custom' ? overlapSeconds : preset);
    if (!rotateMutation.check(overlap)) return;
    await rotateMutation.submit(
      { key, seconds: overlap.value },
      (input, requestId) => rotateApiKey(input.key, input.seconds, requestId),
      async (replacement) => {
        rotating = null;
        onSecret(replacement, key);
        await queryClient.invalidateQueries({ queryKey: apiKeyKeys.root });
      },
      { key: `rotate-${key.id}`, serverFields: { overlap_seconds: 'overlap' } }
    );
  }

  async function pause(key: ApiKey) {
    if (busy) return;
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

<PageHeader title="API keys">
  {#snippet actions()}
    {#if canManage}<a class="button button-primary" href={resolve('keys/new')}> New API key </a>
    {/if}
  {/snippet}
</PageHeader>
{#if !services.limitsEnforced}<div class="key-notice">
    <Callout tone="info">Limit and budget policies are saved but not enforced yet.</Callout>
  </div>{/if}
{#if tableError}<div class="key-notice">
    <Callout tone="danger">{tableError}</Callout>
  </div>{/if}
{#if pauseSavedFor}<p class="muted" role="status">
    {pauseRollout.data?.paused && pauseRollout.data.enforced
      ? 'Pause enforced across serving replicas'
      : 'Pause saved. Enforcement across replicas is not yet confirmed.'}
  </p>{/if}

<div class="filter-bar issuer-filter">
  <FormField label="Created by">
    {#snippet control(attributes)}
      <EntityPicker
        {...attributes}
        source={personOptions}
        bind:value={issuer}
        emptyLabel="Anyone"
        onchange={filterIssuer}
      />
    {/snippet}
  </FormField>
</div>

<QueryView
  query={keys}
  loading="Loading API keys…"
  failure={errorMessage(keys.error)}
  emptyWhen={!keys.isPlaceholderData && !keys.data?.items.length && listState.history.length === 0}
  updating={keys.isPlaceholderData}
>
  {#snippet empty()}
    <EmptyState title={createdBy ? 'No API keys created by this person' : 'No API keys'}>
      {#snippet action()}
        {#if createdBy}<Button onclick={() => filterIssuer('')}>Show all keys</Button>{/if}
        {#if canManage && !createdBy}<a class="button button-primary" href={resolve('keys/new')}> Create first key </a>
        {/if}
      {/snippet}
    </EmptyState>
  {/snippet}
  <ApiKeyTable
    items={keys.data?.items ?? []}
    {canManage}
    limitsEnforced={services.limitsEnforced}
    busy={busy || keys.isPlaceholderData}
    refreshing={keys.isPlaceholderData}
    {busyKey}
    onRotate={openRotation}
    onPause={pause}
    onResume={resume}
    onRevoke={revoke}
  />
  <CursorPagination
    {...cursorPaginationProps(listState, keys.isPlaceholderData ? null : keys.data?.nextCursor)}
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
        class="rotation stack"
        onsubmit={(event) => {
          event.preventDefault();
          if (rotating) void rotate(rotating);
        }}
      >
        <fieldset class="stack" disabled={busy || Boolean(rotateMutation.error)}>
          <SelectField
            label="Previous secret overlap"
            data-autofocus
            bind:value={preset}
            options={overlapOptions}
            onchange={rotateMutation.dismiss}
            hint={preset === '0' ? 'All previous secrets stop working on gateway refresh.' : undefined}
            error={preset !== 'custom' ? rotateMutation.fieldErrors.overlap : undefined}
          />
          {#if preset === 'custom'}
            <InputField
              label="Previous-secret overlap (seconds)"
              inputmode="numeric"
              bind:value={overlapSeconds}
              hint="0 to 86400 seconds (24 hours)."
              error={rotateMutation.fieldErrors.overlap}
            />
          {/if}
        </fieldset>
        {#if rotateMutation.error}<Callout tone="danger">
            {rotateMutation.error} Retry uses the same request and overlap to recover its result. Close this dialog to start
            a new rotation.
          </Callout>{/if}
        <div class="form-actions">
          <Button onclick={close} disabled={busy}>Cancel</Button><Button
            variant="primary"
            type="submit"
            disabled={busy}
            aria-busy={rotateMutation.busy}
          >
            Rotate key
          </Button>
        </div>
      </form>
    {/snippet}
  </SecretDialog>
{/if}

<style>
  .key-notice {
    margin-top: 1rem;
  }

  .issuer-filter :global(.form-field) {
    width: min(18rem, 100%);
  }

  .rotation .form-actions {
    justify-content: flex-end;
  }
</style>
