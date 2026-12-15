<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { apiKeyKeys } from '#lib/domain/api-keys/api.js';
  import { overviewKeys } from '#lib/features/overview/api.js';
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { readResult } from '#lib/editing/result.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { createApiKey, updateApiKey, type ApiKeySecret } from '#lib/features/access/api-keys/api.js';
  import { getApiKey, type ApiKey } from '#lib/domain/api-keys/api.js';
  import ApiKeyPolicyForm from '#lib/features/access/api-keys/ApiKeyPolicyForm.svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import ApiKeySecretDialog from '#lib/features/access/api-keys/ApiKeySecretDialog.svelte';
  import {
    serverFields,
    type ApiKeyPolicyResult,
    type PolicyField
  } from '#lib/features/access/api-keys/apiKeyPolicy.js';
  import { isApiKeyUsable } from './apiKeyLifecycle';
  import type { ConnectionPolicy } from './connectionExample';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import type { Component } from 'svelte';

  const write = useMutation<PolicyField>();

  let {
    keyId,
    RoutingPolicyEditor
  }: {
    keyId?: string;
    RoutingPolicyEditor: Component<
      {
        scope: 'api-key';
        id: string;
        resourceEtag: string;
        canManage: boolean;
        dirty: boolean;
        busy: boolean;
        onSaved: (etag: string, previousEtag: string) => void;
      },
      object,
      'dirty' | 'busy'
    >;
  } = $props();

  const queryClient = useQueryClient();
  const access = useRole();
  const canManage = $derived(access.allows('POST /api/v1/api-keys'));
  let editing = $state<ApiKey | null>(null);
  let policyOpened = $state(false);
  let policyDirty = $state(false);
  let policyBusy = $state(false);
  let issued = $state.raw<{ secret: ApiKeySecret; policy: ConnectionPolicy } | null>(null);
  const loaded = createQuery(() => ({
    queryKey: apiKeyKeys.detail(keyId ?? ''),
    enabled: Boolean(keyId),
    queryFn: ({ signal }) => getApiKey(keyId ?? '', signal)
  }));
  $effect(() => {
    if (loaded.data && editing?.id !== loaded.data.id) edit(loaded.data);
  });
  const canChangeForm = $derived(canManage && (!editing || isApiKeyUsable(editing)));

  function edit(key: ApiKey) {
    policyOpened = false;
    policyDirty = false;
    policyBusy = false;
    editing = key;
    write.dismiss();
  }

  function cancelEdit() {
    if (write.busy || policyBusy) return;
    void goto(resolve('keys'));
  }

  async function refreshSaved(current: () => boolean) {
    const refreshed = await readResult(() =>
      Promise.all([
        queryClient.invalidateQueries({ queryKey: apiKeyKeys.root }, { throwOnError: true }),
        queryClient.invalidateQueries({ queryKey: overviewKeys.root }, { throwOnError: true })
      ])
    );
    if (!refreshed.ok && current())
      write.check(formProblem(`API key saved, but refreshing failed. ${errorMessage(refreshed.error)}`));
  }

  function submit(result: ApiKeyPolicyResult) {
    if (!canManage || write.busy || policyDirty || policyBusy) return Promise.resolve(false);
    if (!write.check(result)) return Promise.resolve(false);
    const command = result.value;
    if (command.kind === 'update') {
      const keyName = command.key.name;
      return write.run(
        () => updateApiKey(command.key, command.input),
        async (result, current) => {
          if (editing?.id === command.key.id)
            editing = {
              ...editing,
              etag: result.etag,
              ...(command.input.expires_at !== undefined ? { expires_at: command.input.expires_at } : {})
            };
          notify(`Saved ${keyName}. Gateways pick up the change within a few seconds.`);
          await refreshSaved(current);
        },
        { key: 'update', serverFields }
      );
    }
    return write.submit(
      command.input,
      (input, requestId) => createApiKey(input, requestId),
      async (result, current) => {
        issued = { secret: result, policy: command.input };
        await refreshSaved(current);
      },
      { key: 'create', serverFields }
    );
  }

  function dismissSecret() {
    issued = null;
    void goto(resolve('keys'));
  }
</script>

<PageTitle title="API keys" />

{#if issued}
  <ApiKeySecretDialog {...issued} context="created" onClose={dismissSecret} />
{/if}

{#if keyId && !editing && loaded.isError && !loaded.data}
  <Callout tone="danger" title="API key didn’t load">
    {errorMessage(loaded.error)}
    {#snippet actions()}<a class="button button-secondary" href={resolve('keys')}> All API keys </a>{/snippet}
  </Callout>
{:else if keyId && !editing}
  <Skeleton label="Loading API key…" />
{:else}
  <ApiKeyPolicyForm
    {editing}
    overlaps={loaded.data?.active_overlaps}
    budget={loaded.data?.budget}
    busy={write.key || (policyBusy ? 'routing' : '')}
    publicationBlocked={policyDirty || policyBusy}
    submitError={write.error}
    canManage={canChangeForm}
    onSubmit={submit}
    onSaved={() => {
      if (keyId && !write.error) void goto(resolve('keys'));
    }}
    onCancel={cancelEdit}
    errors={write.fieldErrors}
  />
{/if}

{#if editing}
  <div
    class="card routing"
    ontogglecapture={(event) => {
      if (event.target instanceof HTMLDetailsElement && event.target.open) policyOpened = true;
    }}
  >
    <Advanced label="Routing policy override">
      {#if policyOpened}
        <RoutingPolicyEditor
          scope="api-key"
          id={editing.id}
          resourceEtag={editing.etag}
          canManage={canManage && !write.busy}
          bind:dirty={policyDirty}
          bind:busy={policyBusy}
          onSaved={(etag, previousEtag) => {
            if (editing?.etag === previousEtag) {
              editing = { ...editing, etag };
            }
          }}
        />
      {/if}
    </Advanced>
  </div>
{/if}

<style>
  .routing {
    max-width: 66rem;
    margin-top: var(--space);
    padding-inline: var(--pad-card);
  }

  .routing > :global(details) {
    border-top: none;
  }
</style>
