<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InlineQueryError from '#lib/components/InlineQueryError.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { FIELDS } from '#lib/copy/glossary.js';
  import { staticOptions } from '#lib/components/entityOptions.js';
  import { agentPublicationOptions, toolsetOptions } from '#lib/domain/options.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { formatDate } from '#lib/format.js';
  import { onMount } from 'svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import { errorMessage, needsReauthentication, unwrap } from '#lib/management/http.js';
  import { apiClient } from '#lib/session/client.js';
  import type { components } from '#lib/management/schema.js';
  import { profileQueries } from '#lib/domain/profile/api.js';
  import { beginIdentityReauthentication } from '#lib/features/identity/profile/api.js';
  import { reauthenticateWithPassword } from '#lib/features/identity/profile/reauthentication.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { agentKeys } from '#lib/features/agents/queries.js';
  import { apiKeyQueries } from '#lib/domain/api-keys/api.js';

  type DelegationConsentRequest = components['schemas']['DelegationConsentRequest'];
  type DelegationConsent = components['schemas']['DelegationConsent'];

  async function getDelegationOptions(keyID: string, signal?: AbortSignal) {
    return unwrap(
      await apiClient.GET('/api/v1/delegation-options', { params: { query: { api_key_id: keyID } }, signal })
    );
  }

  async function createDelegationConsent(input: DelegationConsentRequest): Promise<DelegationConsent> {
    return unwrap(await apiClient.POST('/api/v1/delegation-consents', { body: input }));
  }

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
          profile.data?.projects?.some((project) => project.id === key.project_id && project.role === 'manager'))
    )
  );
  const selectedKey = $derived(manageableKeys.find((key) => key.id === keyID));
  const options = createQuery(() => ({
    queryKey: agentKeys.delegationOptions(keyID),
    queryFn: ({ queryKey, signal }) => getDelegationOptions(queryKey[1], signal),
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
  const toolsetLookup = toolsetOptions();
  const agentPublicationLookup = agentPublicationOptions();
  const eligibleRouteSource = staticOptions(() =>
    (selectedAgent?.eligibleRoutes ?? []).map((route) => ({ value: route, label: route }))
  );
  const eligibleToolsetSource = staticOptions(() =>
    (selectedAgent?.eligibleToolsets ?? []).map((id) => {
      const match = toolsetLookup.data?.find((item) => item.value === id);
      return { value: id, label: match?.label ?? id, detail: match ? id.slice(0, 8) : undefined };
    })
  );
  const eligibleAgentSource = staticOptions(() =>
    (selectedAgent?.eligibleAgents ?? []).map((id) => {
      const match = agentPublicationLookup.data?.find((item) => item.value === id);
      return { value: id, label: match?.label ?? id, detail: match ? id.slice(0, 8) : undefined };
    })
  );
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
    routes.every((route, index) => selectedAgent?.eligibleRoutes.includes(route) && routes.indexOf(route) === index)
  );
  const toolsetsAllowed = $derived(
    toolsets.every(
      (toolset, index) => selectedAgent?.eligibleToolsets.includes(toolset) && toolsets.indexOf(toolset) === index
    )
  );
  const remoteAgentsAllowed = $derived(
    remoteAgents.every(
      (agent, index) => selectedAgent?.eligibleAgents.includes(agent) && remoteAgents.indexOf(agent) === index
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
          await reauthenticateWithPassword(password, 'agent_delegation', selected.api_key_id);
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
            needsReauthentication(cause) &&
            cause.problem.type === 'https://openllmproxy.dev/problems/reauthentication_required'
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
      { key: 'verify', failure: (cause) => errorMessage(cause, 'Could not start identity verification.') }
    );
  }
</script>

{#if role.allows('POST /api/v1/delegation-consents')}
  <section class="card stack-card" aria-labelledby="agent-consent-heading">
    <h2 id="agent-consent-heading">Allow an agent to use a key</h2>
    {#if inventory.isPending || profile.isPending}
      <Skeleton label="Loading keys and project access…" rows={3} />
    {:else if inventory.isError || profile.isError}
      <QueryError
        query={inventory.isError ? inventory : profile}
        onRetry={() =>
          Promise.all([
            ...(inventory.isError ? [inventory.refetch()] : []),
            ...(profile.isError ? [profile.refetch()] : [])
          ])}
      />
    {:else}
      <div class="form-grid">
        <SelectField
          label="Consumer key"
          placeholder="Choose a key"
          options={manageableKeys.map((key) => ({
            value: key.id,
            label: `${key.name} (${key.project_name ?? key.project_id})`
          }))}
          disabled={action.busy}
          bind:value={keyID}
        />
        <SelectField
          label="Agent workload"
          placeholder="Choose a workload"
          options={agents.map((agent) => ({ value: agent.id, label: `${agent.name} (${agent.workload_mapping})` }))}
          disabled={action.busy || !selectedKey || options.isPending}
          bind:value={agentID}
        />
        <FormField label="Allowed inference routes" full>
          {#snippet control(attributes)}
            <EntityPicker
              {...attributes}
              multiple
              source={eligibleRouteSource}
              emptyLabel={selectedAgent
                ? selectedAgent.eligibleRoutes.length
                  ? 'Choose inference routes'
                  : 'No eligible routes'
                : 'Choose a workload first'}
              disabled={action.busy || !selectedAgent}
              bind:value={routeInput}
            />
          {/snippet}
        </FormField>
        <FormField label="Allowed toolsets" full>
          {#snippet control(attributes)}
            <EntityPicker
              {...attributes}
              multiple
              source={eligibleToolsetSource}
              emptyLabel={selectedAgent
                ? selectedAgent.eligibleToolsets.length
                  ? 'Choose toolsets'
                  : 'No eligible toolsets'
                : 'Choose a workload first'}
              disabled={action.busy || !selectedAgent}
              bind:value={toolsetInput}
            />
          {/snippet}
        </FormField>
        <FormField label={FIELDS.allowedRemoteAgents.label} hint={FIELDS.allowedRemoteAgents.hint} full>
          {#snippet control(attributes)}
            <EntityPicker
              {...attributes}
              multiple
              source={eligibleAgentSource}
              emptyLabel={selectedAgent
                ? selectedAgent.eligibleAgents.length
                  ? 'Choose A2A agents'
                  : 'No eligible A2A agents'
                : 'Choose a workload first'}
              disabled={action.busy || !selectedAgent}
              bind:value={remoteAgentInput}
            />
          {/snippet}
        </FormField>
      </div>
      {#if selectedKey && options.isError}
        <InlineQueryError query={options} />
      {:else if selectedKey && options.isSuccess && agents.length === 0}
        <p class="inline-status">No eligible agents have access to a route, toolset or agent for this key</p>
      {/if}
      {#if selectedAgent}
        {#if routes.length > 0 && !routesAllowed}
          <p class="inline-problem" role="alert">Choose only eligible routes.</p>
        {/if}
        {#if toolsets.length > 0 && !toolsetsAllowed}
          <p class="inline-problem" role="alert">Choose only eligible toolsets.</p>
        {/if}
        {#if remoteAgents.length > 0 && !remoteAgentsAllowed}
          <p class="inline-problem" role="alert">Choose only remote agents listed above.</p>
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
            <p>Remote agents {remoteAgents.join(', ')}</p>
            <p>OLP cannot count or stop hidden remote iterations</p>
          {/if}
          <p>The key pays for the request. The consent expires after five minutes and can be used once</p>
        </Callout>
      {/if}
      {#if identityVerified}
        <Callout tone="success">
          Identity verified. Select the workload and resources again, then confirm within five minutes.
        </Callout>
      {:else}
        <InputField
          label="Current password"
          type="password"
          autocomplete="current-password"
          disabled={action.busy}
          bind:value={password}
        />
      {/if}
      <FormErrorSummary message={action.error} />
      <div class="page-actions">
        <Button variant="primary" disabled={action.busy || !ready} busy={action.key === 'confirm'} onclick={confirm}>
          Confirm agent access
        </Button>
        {#if !identityVerified}
          <Button
            variant="quiet"
            disabled={action.busy || !selectedKey}
            busy={action.key === 'verify'}
            onclick={verifyIdentity}
          >
            Verify with linked identity
          </Button>
        {/if}
      </div>
      {#if consent}
        <Callout tone="success">
          Copy this one-use consent code to the selected agent through your approved channel. It expires at {formatDate(
            consent.expires_at
          )}.
        </Callout>
        <InputField label="Consent code" readonly value={consent.consent} />
        <InputField
          label={FIELDS.pairBudgetId.label}
          hint={FIELDS.pairBudgetId.hint}
          readonly
          size={64}
          value={consent.delegation_pair_digest}
        />
      {/if}
    {/if}
  </section>
{/if}
