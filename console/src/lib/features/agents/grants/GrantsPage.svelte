<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { onMount, untrack } from 'svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { publicationQueries } from '#lib/domain/publications/api.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { confirmDiscardChanges, guardUnsavedChanges, hasChanges } from '#lib/editing/unsavedChanges.js';
  import { agentKeys, agentQueries } from '#lib/features/agents/queries.js';
  import DelegationConsent from './DelegationConsent.svelte';
  import AgentAuthorizationForm from './AgentAuthorizationForm.svelte';
  import GrantStanding from './GrantStanding.svelte';
  import GrantsServerAuthorization from './GrantsServerAuthorization.svelte';
  import { getServer, saveServer } from '#lib/features/agents/servers/serverApi.js';
  import { listMCPGrants, revokeMCPGrant } from './grantsApi.js';
  import { PersonalGrantEnrollment } from './grantEnrollment.svelte.js';
  import { authorizationDraft, authorizationFields, initialState, type Fields, type PageState } from './grantsState.js';

  const enrollment = new PersonalGrantEnrollment();
  const grantView = $derived(enrollment.view);
  let pageState = $state(initialState());
  let selectionEpoch = 0;
  const access = useRole();
  const client = useQueryClient();
  const saveMutation = useMutation();
  const revokeAction = useAction();
  const working = $derived(saveMutation.busy || revokeAction.busy || grantView.busy);
  const pageError = $derived(saveMutation.error || revokeAction.error || grantView.error);
  const grants = createQuery(() => ({ queryKey: agentKeys.grants(), queryFn: ({ signal }) => listMCPGrants(signal) }));
  const servers = createQuery(() => ({ ...agentQueries.servers(), enabled: access.allows('GET /api/v1/mcp-servers') }));
  const selectedServerId = $derived(pageState.selection.id);
  const serverDetail = createQuery(() => ({
    queryKey: agentKeys.server(selectedServerId),
    queryFn: ({ signal }) => getServer(selectedServerId, signal),
    enabled: Boolean(selectedServerId)
  }));
  const agents = createQuery(() => ({
    ...publicationQueries.list('agents'),
    enabled: access.allows('GET /api/v1/agents')
  }));
  const canManage = $derived(access.allows('POST /api/v1/mcp-servers/{server_id}/grant-enrollments'));
  const canManageAgents = $derived(access.allows('POST /api/v1/agents/{agent_id}/grant-enrollments'));
  const isDirty = $derived(
    pageState.server !== null &&
      hasChanges(authorizationDraft(pageState.server), authorizationFields($state.snapshot(pageState.fields)))
  );
  guardUnsavedChanges(() => isDirty);

  const captureOwner = usePrincipalLifetime(() => {
    selectionEpoch += 1;
    pageState = initialState();
  });
  const patch = (values: Partial<PageState>) => {
    pageState = { ...pageState, ...values };
  };
  const setField = (field: keyof Fields, value: string) => {
    pageState = { ...pageState, fields: { ...pageState.fields, [field]: value } };
  };
  const clearProblems = () => {
    saveMutation.dismiss();
    revokeAction.dismiss();
  };

  $effect(() => {
    const loaded = serverDetail.data;
    const selectedId = selectedServerId;
    if (!selectedId || !loaded || loaded.id !== selectedId) return;
    const current = untrack(() => pageState.server);
    if (current === null || current.id !== loaded.id) {
      pageState = { ...untrack(() => pageState), server: loaded, fields: { ...authorizationDraft(loaded), keyID: '' } };
      return;
    }
    if (current !== loaded && !untrack(() => isDirty)) {
      const existingFields = untrack(() => pageState.fields);
      pageState = {
        ...untrack(() => pageState),
        server: loaded,
        fields: { ...authorizationDraft(loaded), keyID: existingFields.keyID }
      };
    }
  });

  function consumeLocation(location: URL) {
    const sanitized = enrollment.consumeLocation(location);
    if (sanitized !== null) {
      clearProblems();
      const search = new URL(sanitized, location).search;
      void goto(resolve(`agents/grants${search}`), { replace: true, reset: false, state: page.state });
    }
  }
  onMount(() => consumeLocation(new URL(window.location.href)));

  async function selectServer(requested: string): Promise<boolean> {
    if (requested === pageState.selection.id) return true;
    if (!(await confirmDiscardChanges(isDirty))) return false;
    selectionEpoch += 1;
    saveMutation.reset();
    revokeAction.dismiss();
    enrollment.reset();
    pageState = { ...initialState(), selection: { id: requested } };
    return true;
  }

  async function saveConfiguration() {
    const observed = pageState;
    if (!observed.server || working) return;
    const owner = captureOwner();
    const epoch = selectionEpoch;
    const active = () => owner() && selectionEpoch === epoch;
    const fields = $state.snapshot(observed.fields);
    clearProblems();
    await saveMutation.submit(
      {
        current: observed.server,
        input: {
          name: observed.server.name,
          endpoint: observed.server.endpoint,
          enabled: observed.server.enabled,
          delegation: fields.delegatedIssuer.trim()
            ? { issuer: fields.delegatedIssuer.trim(), audience: fields.delegatedAudience.trim() }
            : null,
          ...(fields.signingKey ? { delegation_private_key: fields.signingKey } : {}),
          ...(fields.entraClientSecret ? { entra_client_secret: fields.entraClientSecret } : {}),
          oauth: {
            client_id: fields.clientID.trim(),
            audience: fields.audience.trim(),
            scopes: fields.scopes.trim().split(/\s+/),
            ...(fields.entraIssuer.trim()
              ? { entra_obo: { issuer: fields.entraIssuer.trim() } }
              : { authorization_endpoint: fields.authorizationEndpoint.trim() }),
            token_endpoint: fields.tokenEndpoint.trim(),
            ...(!fields.entraIssuer.trim() && fields.deviceEndpoint.trim()
              ? { device_authorization_endpoint: fields.deviceEndpoint.trim() }
              : {})
          }
        }
      },
      (submission, requestId) => saveServer(submission.current, submission.input, requestId),
      async (saved, current) => {
        if (!active() || !current()) return;
        client.setQueryData(agentKeys.server(saved.id), saved);
        // Accept canonical server values only for fields the operator has not
        // edited since submitting. This also clears unchanged write-only secrets.
        const next: Fields = { ...authorizationDraft(saved), keyID: pageState.fields.keyID };
        for (const key of Object.keys(fields) as (keyof Fields)[]) {
          if (pageState.fields[key] !== fields[key]) next[key] = pageState.fields[key];
        }
        patch({ server: saved, fields: next });
        notify('Personal authorization configuration saved');
        await client.invalidateQueries({ queryKey: agentKeys.servers() }, { throwOnError: true });
      },
      { acceptPrefix: 'Write saved, but refreshing failed.' }
    );
  }

  let activeAction = $state('');

  async function startEnrollment() {
    if (!pageState.server || working) return;
    clearProblems();
    activeAction = 'server-enroll';
    try {
      await enrollment.begin({ kind: 'server', id: pageState.server.id, keyId: pageState.fields.keyID });
    } finally {
      activeAction = '';
    }
  }
  async function startAgentEnrollment() {
    if (working) return;
    clearProblems();
    activeAction = 'agent-enroll';
    try {
      await enrollment.begin({ kind: 'agent', id: pageState.agentID, keyId: pageState.agentKeyID });
    } finally {
      activeAction = '';
    }
  }

  async function runEnrollment(key: string, action: () => Promise<void>) {
    clearProblems();
    activeAction = key;
    try {
      await action();
    } finally {
      activeAction = '';
    }
  }

  async function revoke(grantID: string) {
    if (
      !(await confirmAction({
        title: 'Revoke this grant?',
        body: 'The agent can no longer act through this connection.',
        confirmLabel: 'Revoke grant',
        danger: true
      }))
    )
      return;
    const owner = captureOwner();
    clearProblems();
    await revokeAction.run(
      () => revokeMCPGrant(grantID),
      async (_, current) => {
        if (owner() && current()) {
          await client.invalidateQueries({ queryKey: agentKeys.grants() }, { throwOnError: true });
        }
      },
      { key: grantID, acceptPrefix: 'Write saved, but refreshing failed.' }
    );
  }
</script>

<svelte:window onhashchange={() => consumeLocation(new URL(window.location.href))} />

<PageTitle title="Personal tool grants" />
<PageHeader title="My connections" />
<DelegationConsent />
<FormErrorSummary message={pageError} />
{#if grantView.handoffToken}
  <section class="card stack-card">
    <h2>Claim enrollment</h2>
    <p class="section-help">This one-use link binds enrollment to your signed-in account</p>
    <div class="page-actions">
      <Button
        variant="primary"
        disabled={working}
        busy={activeAction === 'claim'}
        onclick={() => runEnrollment('claim', enrollment.claim)}
      >
        Claim enrollment
      </Button>
    </div>
  </section>
{/if}
{#if grantView.enrollmentID && !grantView.handoffToken && grantView.authorization?.state !== 'active'}
  <section class="card stack-card">
    <h2>Authorize personal access</h2>
    {#if grantView.callbackCode}
      <div class="page-actions">
        <Button
          variant="primary"
          disabled={working}
          busy={activeAction === 'callback'}
          onclick={() => runEnrollment('callback', enrollment.completeCallback)}
        >
          Complete authorization
        </Button>
      </div>
    {:else if grantView.authorization?.device}
      <p>
        Enter <code>{grantView.authorization.device.user_code}</code> at
        <a href={grantView.authorization.device.verification_url} target="_blank" rel="noreferrer">
          the authorization page
        </a>
      </p>
      <p class="section-help">
        Check again after {grantView.authorization.device.interval} seconds
      </p>
      <div class="page-actions">
        <Button
          variant="primary"
          disabled={working}
          busy={activeAction === 'poll'}
          onclick={() => runEnrollment('poll', enrollment.poll)}
        >
          Check device approval
        </Button>
      </div>
    {:else if grantView.authorization?.authorization_url}
      <div class="page-actions">
        <a class="button button-primary" href={grantView.authorization.authorization_url}> Sign in upstream </a>
      </div>
    {:else}
      <div class="page-actions">
        <Button
          variant="primary"
          disabled={working}
          busy={activeAction === 'authorization_code'}
          onclick={() => runEnrollment('authorization_code', () => enrollment.authorize('authorization_code'))}
        >
          Authorize in browser
        </Button>
        <Button
          variant="secondary"
          disabled={working}
          busy={activeAction === 'device_code'}
          onclick={() => runEnrollment('device_code', () => enrollment.authorize('device_code'))}
        >
          Use device authorization
        </Button>
      </div>
    {/if}
  </section>
{/if}

{#if canManage}
  <GrantsServerAuthorization
    {pageState}
    {servers}
    {serverDetail}
    {working}
    busy={activeAction === 'server-enroll'}
    {setField}
    {selectServer}
    {saveConfiguration}
    {startEnrollment}
  />
{/if}
{#if canManageAgents}
  <section class="section">
    <h2>Agent authorization</h2>
    <AgentAuthorizationForm
      {pageState}
      {agents}
      {working}
      busy={activeAction === 'agent-enroll'}
      {patch}
      {enrollment}
      {startAgentEnrollment}
    />
  </section>
{/if}
{#if grantView.enrollmentURL}<div class="page-actions continue">
    <a
      class="button button-primary"
      href={grantView.enrollmentURL}
      onclick={(event) => {
        event.preventDefault();
        consumeLocation(new URL(new URL(grantView.enrollmentURL, window.location.href).hash, window.location.href));
      }}
    >
      Continue personal enrollment
    </a>
  </div>{/if}
<GrantStanding {grants} {working} revokingId={revokeAction.key} onRevoke={revoke} />

<style>
  .continue {
    margin-top: var(--space);
  }
</style>
