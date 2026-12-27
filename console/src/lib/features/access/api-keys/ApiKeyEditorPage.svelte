<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { apiKeyKeys } from '#lib/domain/api-keys/api.js';
  import { getOverview, overviewKeys } from '#lib/features/overview/api.js';
  import { setupProgress } from '#lib/features/overview/setupProgress.js';
  import { isFirstRequestVerified } from '#lib/features/overview/setupVerification.svelte.js';
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { readResult } from '#lib/editing/result.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    createApiKey,
    resetApiKeySpend,
    updateApiKey,
    type ApiKeySecret
  } from '#lib/features/access/api-keys/api.js';
  import { getApiKey, type ApiKey } from '#lib/domain/api-keys/api.js';
  import ApiKeyPolicyForm from '#lib/features/access/api-keys/ApiKeyPolicyForm.svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import ApiKeySecretDialog, {
    type SecretDialogDestination
  } from '#lib/features/access/api-keys/ApiKeySecretDialog.svelte';
  import ApiKeyConnectSection from './ApiKeyConnectSection.svelte';
  import {
    serverFields,
    type ApiKeyPolicyResult,
    type PolicyField
  } from '#lib/features/access/api-keys/apiKeyPolicy.js';
  import { isApiKeyUsable } from './apiKeyLifecycle';
  import type { ConnectionPolicy } from './connectionExample';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import { createRule, deleteRule, notificationQueries, updateRule } from '#lib/features/notifications/api.js';
  import { saveInlineAlerts, type InlineAlertsPlan } from '#lib/features/budgets/inlineAlerts.js';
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
  const canResetSpend = $derived(access.allows('POST /api/v1/api-keys/{api_key_id}/reset-spend'));
  let editing = $state<ApiKey | null>(null);
  let policyDirty = $state(false);
  let policyBusy = $state(false);
  let issued = $state.raw<{ secret: ApiKeySecret; policy: ConnectionPolicy } | null>(null);
  const overview = createQuery(() => ({
    queryKey: overviewKeys.summary(),
    queryFn: ({ signal }) => getOverview(signal),
    enabled: Boolean(issued) && access.allows('GET /api/v1/overview')
  }));
  const setupInProgress = $derived(
    Boolean(
      overview.data &&
      !setupProgress(overview.data, access.user, { verifiedRequest: isFirstRequestVerified() }).complete
    )
  );
  const loaded = createQuery(() => ({
    queryKey: apiKeyKeys.detail(keyId ?? ''),
    enabled: Boolean(keyId),
    queryFn: ({ signal }) => getApiKey(keyId ?? '', signal)
  }));
  const modelLimitNames = $derived(loaded.data ? Object.keys(loaded.data.model_limits ?? {}) : undefined);
  $effect(() => {
    if (loaded.data && editing?.id !== loaded.data.id) edit(loaded.data);
  });
  const canChangeForm = $derived(canManage && (!editing || isApiKeyUsable(editing)));

  function edit(key: ApiKey) {
    policyDirty = false;
    policyBusy = false;
    editing = key;
    write.dismiss();
  }

  function cancelEdit() {
    if (write.busy || policyBusy) return;
    void goto(resolve('keys'));
  }

  async function refreshSaved(
    current: () => boolean,
    includeNotifications = false,
    failurePrefix = 'API key saved, but refreshing failed.'
  ) {
    const refreshed = await readResult(() =>
      Promise.all([
        queryClient.invalidateQueries({ queryKey: apiKeyKeys.root }, { throwOnError: true }),
        queryClient.invalidateQueries({ queryKey: overviewKeys.root }, { throwOnError: true }),
        ...(includeNotifications
          ? [queryClient.invalidateQueries({ queryKey: notificationQueries.root }, { throwOnError: true })]
          : [])
      ])
    );
    if (!refreshed.ok && current()) write.check(formProblem(`${failurePrefix} ${errorMessage(refreshed.error)}`));
  }

  function submit(result: ApiKeyPolicyResult, alertsPlan: InlineAlertsPlan | null = null) {
    if (!canManage || write.busy || policyDirty || policyBusy) return Promise.resolve(false);
    if (!write.check(result)) return Promise.resolve(false);
    const command = result.value;
    if (command.kind === 'update') {
      const keyName = command.key.name;
      let alertSyncFailed = false;
      return write.run(
        async () => {
          const updated = await updateApiKey(command.key, command.input);
          if (editing?.id === command.key.id) {
            editing = {
              ...editing,
              etag: updated.etag,
              enforcement_mode: command.input.enforcement_mode ?? editing.enforcement_mode,
              ...(command.input.expires_at !== undefined ? { expires_at: command.input.expires_at } : {})
            };
          }
          if (alertsPlan) {
            try {
              await saveInlineAlerts(alertsPlan, {
                subjectKind: 'api_key',
                subjectId: command.key.id,
                projectId: command.key.project_id ?? null,
                subjectLabel: command.input.name || keyName,
                create: createRule,
                update: updateRule,
                remove: deleteRule
              });
            } catch (cause) {
              alertSyncFailed = true;
              await Promise.allSettled([
                queryClient.invalidateQueries({ queryKey: apiKeyKeys.root }),
                queryClient.invalidateQueries({ queryKey: overviewKeys.root }),
                queryClient.invalidateQueries({ queryKey: notificationQueries.root })
              ]);
              throw cause;
            }
          }
          return updated;
        },
        async (_updated, current) => {
          notify(`Saved ${keyName}. Gateways pick up the change within a few seconds.`);
          await refreshSaved(current, Boolean(alertsPlan));
        },
        {
          key: 'update',
          serverFields,
          failure: (cause) =>
            alertSyncFailed
              ? `API key saved, but threshold alerts could not be updated. ${errorMessage(cause)}`
              : errorMessage(cause)
        }
      );
    }
    let alertSyncFailed = false;
    return write.submit(
      command.input,
      async (input, requestId) => {
        const created = await createApiKey(input, requestId);
        issued = { secret: created, policy: command.input };
        if (alertsPlan) {
          try {
            await saveInlineAlerts(alertsPlan, {
              subjectKind: 'api_key',
              subjectId: created.id,
              projectId: command.input.project_id ?? null,
              subjectLabel: command.input.name,
              create: createRule,
              update: updateRule,
              remove: deleteRule
            });
          } catch (cause) {
            alertSyncFailed = true;
            await Promise.allSettled([
              queryClient.invalidateQueries({ queryKey: apiKeyKeys.root }),
              queryClient.invalidateQueries({ queryKey: overviewKeys.root }),
              queryClient.invalidateQueries({ queryKey: notificationQueries.root })
            ]);
            throw cause;
          }
        }
        return created;
      },
      async (_created, current) => {
        await refreshSaved(current, Boolean(alertsPlan));
      },
      {
        key: 'create',
        serverFields,
        failure: (cause) =>
          alertSyncFailed
            ? `API key created, but threshold alerts could not be saved. ${errorMessage(cause)}`
            : errorMessage(cause)
      }
    );
  }

  function resetSpend(model?: string) {
    if (!editing || !canResetSpend || write.busy || policyBusy) return;
    const target = editing;
    void write.submit(
      { target, model },
      ({ target: key, model: targetModel }, requestId) => resetApiKeySpend(key, requestId, targetModel),
      async (result, current) => {
        if (editing?.id === target.id) {
          editing = { ...editing, etag: result.etag, spend_reset_at: result.spend_reset_at };
        }
        notify(model ? `Reset spend for ${target.name} (${model}).` : `Reset spend for ${target.name}.`);
        await refreshSaved(current, false, 'Spend reset, but refreshing failed.');
      },
      { key: 'reset-spend', serverFields }
    );
  }

  function dismissSecret(destination: SecretDialogDestination = 'keys', routeSlug?: string) {
    issued = null;
    if (destination === 'overview') {
      void goto(resolve(''));
      return;
    }
    if (destination === 'playground') {
      void goto(resolve(routeSlug ? `playground?route=${encodeURIComponent(routeSlug)}` : 'playground'));
      return;
    }
    void goto(resolve('keys'));
  }
</script>

<PageTitle title="API keys" />

{#if issued}
  <ApiKeySecretDialog {...issued} context="created" {setupInProgress} onClose={dismissSecret} />
{/if}

{#if keyId && !editing && loaded.isError && !loaded.data}
  <QueryError query={loaded} title="API key didn’t load">
    {#snippet secondaryActions()}
      <a class="button button-secondary button-sm" href={resolve('keys')}> All API keys </a>
    {/snippet}
  </QueryError>
{:else if keyId && !editing}
  <Skeleton label="Loading API key…" />
{:else}
  <ApiKeyPolicyForm
    {editing}
    overlaps={loaded.data?.active_overlaps}
    budget={loaded.data?.budget}
    {modelLimitNames}
    busy={write.key || (policyBusy ? 'routing' : '')}
    publicationBlocked={policyDirty || policyBusy}
    submitError={write.error}
    canManage={canChangeForm}
    onSubmit={submit}
    onSaved={() => {
      if (keyId && !write.error) void goto(resolve('keys'));
    }}
    onCancel={cancelEdit}
    onResetSpend={resetSpend}
    {canResetSpend}
    errors={write.fieldErrors}
  />
{/if}

{#if editing}
  {#key editing.id}
    <div class="card routing">
      <Advanced label="Connect with this key" defer>
        <ApiKeyConnectSection policy={editing} />
      </Advanced>
    </div>
    <div class="card routing">
      <Advanced label="Routing policy override" defer>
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
      </Advanced>
    </div>
  {/key}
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
