<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { formatDate } from '#lib/format.js';
  import { onMount } from 'svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import { ApiProblem, errorMessage } from '#lib/management/http.js';
  import { profileQueries } from '#lib/domain/profile/queries.js';
  import { beginIdentityReauthentication } from '#lib/features/identity/profile/api.js';
  import { reauthenticateWithPassword } from '#lib/features/identity/profile/reauthentication.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { agentKeys } from './agentKeys';
  import {
    createDelegationConsent,
    getDelegationOptions,
    type DelegationConsent,
    type DelegationConsentRequest
  } from './delegationApi';
  import { apiKeyQueries } from '#lib/domain/api-keys/queries.js';

  const role = useRole();
  const inventory = createQuery(() => ({
    ...apiKeyQueries.all(),
    enabled: role.allows('POST /api/v1/delegation-consents')
  }));
  const profile = createQuery(() => ({
    ...profileQueries.current(),
    enabled: role.allows('POST /api/v1/delegation-consents')
  }));
  let keyID = $state('');
  let agentID = $state('');
  let routeInput = $state('');
  let toolsetInput = $state('');
  let remoteAgentInput = $state('');
  let password = $state('');
  let verifiedKey = $state('');

  let consent = $state<DelegationConsent | null>(null);
  const action = useAction();
  const owner = usePrincipalLifetime(() => {
    keyID = '';
    agentID = '';
    routeInput = '';
    toolsetInput = '';
    remoteAgentInput = '';
    password = '';
    verifiedKey = '';
    consent = null;
    action.reset();
  });
  const manageableKeys = $derived(
    (inventory.data ?? []).filter(
      (key) =>
        key.project_id &&
        !key.workload_issuer_id &&
        !key.revoked_at &&
        key.scopes.includes('delegate') &&
        (profile.data?.access_scope === 'global' ||
          profile.data?.projects?.some(
            (project) =>
              project.id === key.project_id && project.role === 'manager'
          ))
    )
  );
  const selectedKey = $derived(manageableKeys.find((key) => key.id === keyID));
  const options = createQuery(() => ({
    queryKey: agentKeys.delegationOptions(keyID),
    queryFn: ({ queryKey, signal }) =>
      getDelegationOptions(queryKey[1], signal),
    enabled: !!selectedKey && role.allows('GET /api/v1/delegation-options')
  }));
  const agents = $derived(
    (options.data?.agents ?? []).flatMap((option) => {
      const agent = inventory.data?.find((key) => key.id === option.id);
      return agent
        ? [
            {
              ...agent,
              eligibleRoutes: option.allowed_routes,
              eligibleToolsets: option.allowed_toolsets ?? [],
              eligibleAgents: option.allowed_agents ?? []
            }
          ]
        : [];
    })
  );
  const selectedAgent = $derived(agents.find((agent) => agent.id === agentID));
  const routes = $derived(
    routeInput
      .split(',')
      .map((route) => route.trim())
      .filter(Boolean)
  );
  const toolsets = $derived(
    toolsetInput
      .split(',')
      .map((toolset) => toolset.trim())
      .filter(Boolean)
  );
  const remoteAgents = $derived(
    remoteAgentInput
      .split(',')
      .map((agent) => agent.trim())
      .filter(Boolean)
  );
  const routesAllowed = $derived(
    routes.every(
      (route, index) =>
        selectedAgent?.eligibleRoutes.includes(route) &&
        routes.indexOf(route) === index
    )
  );
  const toolsetsAllowed = $derived(
    toolsets.every(
      (toolset, index) =>
        selectedAgent?.eligibleToolsets.includes(toolset) &&
        toolsets.indexOf(toolset) === index
    )
  );
  const remoteAgentsAllowed = $derived(
    remoteAgents.every(
      (agent, index) =>
        selectedAgent?.eligibleAgents.includes(agent) &&
        remoteAgents.indexOf(agent) === index
    )
  );
  const identityVerified = $derived(!!verifiedKey && verifiedKey === keyID);
  const ready = $derived(
    !!selectedKey &&
      !!selectedAgent &&
      (routes.length > 0 || toolsets.length > 0 || remoteAgents.length > 0) &&
      routesAllowed &&
      toolsetsAllowed &&
      remoteAgentsAllowed
  );

  onMount(() => {
    const parameters = new URLSearchParams(window.location.search);
    if (parameters.get('reauthenticated') === 'agent_delegation') {
      verifiedKey = parameters.get('resource_id') ?? '';
      keyID = verifiedKey;
    }
  });

  async function confirm() {
    if (action.busy || !ready) return;
    const current = owner();
    const selected: DelegationConsentRequest = {
      api_key_id: keyID,
      agent_id: agentID,
      scopes: [
        ...(routes.length ? (['inference'] as const) : []),
        ...(toolsets.length ? (['tools'] as const) : []),
        ...(remoteAgents.length ? (['agents'] as const) : [])
      ],
      ...(routes.length ? { allowed_routes: routes } : {}),
      ...(toolsets.length ? { allowed_toolsets: toolsets } : {}),
      ...(remoteAgents.length ? { allowed_agents: remoteAgents } : {})
    };
    consent = null;
    await action.run(
      async () => {
        if (verifiedKey !== selected.api_key_id) {
          await reauthenticateWithPassword(
            password,
            'agent_delegation',
            selected.api_key_id
          );
          if (!current()) return null;
          password = '';
        }
        return createDelegationConsent(selected);
      },
      (result) => {
        if (result == null) return;
        verifiedKey = '';
        consent = result;
      },
      {
        key: 'confirm',
        failure: (cause) => {
          if (
            cause instanceof ApiProblem &&
            cause.problem.status === 428 &&
            cause.problem.type ===
              'https://openllmproxy.dev/problems/reauthentication_required'
          ) {
            verifiedKey = '';
          }
          return errorMessage(cause, 'Could not authorize this agent.');
        }
      }
    );
  }

  async function verifyIdentity() {
    if (action.busy || !selectedKey) return;
    await action.run(
      () => beginIdentityReauthentication('agent_delegation', selectedKey.id),
      (url) => {
        window.location.assign(url);
      },
      {
        key: 'verify',
        failure: (cause) =>
          errorMessage(cause, 'Could not start identity verification.')
      }
    );
  }
</script>

{#if role.allows('POST /api/v1/delegation-consents')}
  <section class="card stack-card" aria-labelledby="agent-consent-heading">
    <h2 id="agent-consent-heading">Allow an agent to use a key</h2>
    <p class="section-help">
      Choose a key you manage and an agent-enabled workload in the same project.
      Access is limited by both policies.
    </p>
    {#if inventory.isPending || profile.isPending}
      <Skeleton label="Loading keys and project access…" rows={3} />
    {:else if inventory.isError || profile.isError}
      <Callout tone="danger">
        Keys or project access could not be loaded.
      </Callout>
    {:else}
      <div class="form-grid">
        <label class="form-field">
          Consumer key
          <select id="delegation-key" bind:value={keyID} disabled={action.busy}>
            <option value="">Choose a key</option>
            {#each manageableKeys as key (key.id)}<option value={key.id}>
                {key.name} ({key.project_name ?? key.project_id})
              </option>{/each}
          </select>
        </label>
        <label class="form-field">
          Agent workload
          <select
            id="delegation-agent"
            bind:value={agentID}
            disabled={action.busy || !selectedKey || options.isPending}
          >
            <option value="">Choose a workload</option>
            {#each agents as agent (agent.id)}<option value={agent.id}>
                {agent.name} ({agent.workload_mapping})
              </option>{/each}
          </select>
        </label>
        <label class="form-field full">
          Allowed inference routes
          <input
            bind:value={routeInput}
            disabled={action.busy}
            placeholder="route-one, route-two"
          />
          {#if selectedAgent}
            <small>
              Available routes {selectedAgent.eligibleRoutes.join(', ') ||
                'None'}
            </small>
          {/if}
        </label>
        <label class="form-field full">
          Allowed toolsets
          <input
            bind:value={toolsetInput}
            disabled={action.busy}
            placeholder="toolset UUIDs separated by commas"
          />
          {#if selectedAgent}
            <small>
              Available toolsets {selectedAgent.eligibleToolsets.join(', ') ||
                'None'}
            </small>
          {/if}
        </label>
        <label class="form-field full">
          Allowed A2A agents
          <input
            bind:value={remoteAgentInput}
            disabled={action.busy}
            placeholder="agent UUIDs separated by commas"
          />
          {#if selectedAgent}
            <small>
              Available A2A agents {selectedAgent.eligibleAgents.join(', ') ||
                'None'}
            </small>
          {/if}
        </label>
      </div>
      {#if selectedKey && options.isError}
        <p class="inline-problem" role="alert">
          Eligible agents and resources could not be loaded.
        </p>
      {:else if selectedKey && options.isSuccess && agents.length === 0}
        <p class="inline-status">
          No eligible agents have access to a route, toolset or agent for this
          key
        </p>
      {/if}
      {#if selectedAgent}
        <p class="section-help">
          Enter unique route names, toolset UUIDs and agent UUIDs separated by
          commas
        </p>
        {#if routes.length > 0 && !routesAllowed}
          <p class="inline-problem" role="alert">
            Choose only routes listed above.
          </p>
        {/if}
        {#if toolsets.length > 0 && !toolsetsAllowed}
          <p class="inline-problem" role="alert">
            Choose only toolsets listed above.
          </p>
        {/if}
        {#if remoteAgents.length > 0 && !remoteAgentsAllowed}
          <p class="inline-problem" role="alert">
            Choose only A2A agents listed above
          </p>
        {/if}
      {/if}
      {#if ready}
        <Callout>
          <p>
            Allow {selectedAgent?.name} to use {selectedKey?.name} in {selectedKey?.project_name ??
              selectedKey?.project_id}
          </p>
          {#if routes.length}<p>Inference routes {routes.join(', ')}</p>{/if}
          {#if toolsets.length}<p>Toolsets {toolsets.join(', ')}</p>{/if}
          {#if remoteAgents.length}
            <p>A2A agents {remoteAgents.join(', ')}</p>
            <p>OLP cannot count or stop hidden remote iterations</p>
          {/if}
          <p>
            The key pays for the request. The consent expires after five minutes
            and can be used once
          </p>
        </Callout>
      {/if}
      {#if identityVerified}
        <Callout tone="success">
          Identity verified. Select the workload and resources again, then
          confirm within five minutes.
        </Callout>
      {:else}
        <label class="form-field">
          Current password
          <input
            type="password"
            autocomplete="current-password"
            bind:value={password}
            disabled={action.busy}
          />
        </label>
      {/if}
      {#if action.error}<p class="inline-problem" role="alert">
          {action.error}
        </p>{/if}
      <div class="page-actions">
        <button
          class="button button-primary"
          type="button"
          disabled={action.busy || !ready}
          onclick={confirm}
        >
          Confirm agent access
        </button>
        {#if !identityVerified}
          <button
            class="button button-quiet"
            type="button"
            disabled={action.busy || !selectedKey}
            onclick={verifyIdentity}
          >
            Verify with linked identity
          </button>
        {/if}
      </div>
      {#if consent}
        <Callout tone="success">
          Copy this one-use consent code to the selected agent through your
          approved channel. It expires at {formatDate(consent.expires_at)}.
        </Callout>
        <label class="form-field">
          Consent code <input readonly value={consent.consent} />
        </label>
        <label class="form-field">
          Pair budget ID
          <input readonly size="64" value={consent.delegation_pair_digest} />
        </label>
      {/if}
    {/if}
  </section>
{/if}
