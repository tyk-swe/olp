<script lang="ts">
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { onMount } from 'svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { publicationQueries } from '#lib/domain/publications/queries.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { readResult } from '#lib/editing/result.js';
  import { agentKeys } from './agentKeys';
  import DelegationConsent from './DelegationConsent.svelte';
  import AgentAuthorizationForm from './AgentAuthorizationForm.svelte';
  import GrantStanding from './GrantStanding.svelte';
  import GrantsServerAuthorization from './GrantsServerAuthorization.svelte';
  import { getServer, listServers, saveServer } from './serverApi';
  import { listMCPGrants, revokeMCPGrant } from './grants/api';
  import { PersonalGrantEnrollment } from './grantEnrollment.svelte';
  import { initialState, type Fields, type PageState } from './grantsState.js';

  const enrollment = new PersonalGrantEnrollment();
  const grantView = $derived(enrollment.view);
  let pageState = $state(initialState());
  let selectionEpoch = 0;
  let loadFailure = $state('');
  const access = useRole();
  const client = useQueryClient();
  const saveMutation = useMutation();
  const revokeAction = useAction();
  const working = $derived(
    saveMutation.busy || revokeAction.busy || grantView.busy
  );
  const pageError = $derived(
    saveMutation.error || revokeAction.error || loadFailure || grantView.error
  );
  const grants = createQuery(() => ({
    queryKey: agentKeys.grants(),
    queryFn: ({ signal }) => listMCPGrants(signal)
  }));
  const servers = createQuery(() => ({
    queryKey: agentKeys.servers(),
    queryFn: ({ signal }) => listServers(signal),
    enabled: access.allows('GET /api/v1/mcp-servers')
  }));
  const agents = createQuery(() => ({
    ...publicationQueries.list('agents'),
    enabled: access.allows('GET /api/v1/agents')
  }));
  const canManage = $derived(
    access.allows('POST /api/v1/mcp-servers/{server_id}/grant-enrollments')
  );
  const canManageAgents = $derived(
    access.allows('POST /api/v1/agents/{agent_id}/grant-enrollments')
  );
  const captureOwner = usePrincipalLifetime(() => {
    selectionEpoch += 1;
    pageState = initialState();
    loadFailure = '';
  });
  const patch = (values: Partial<PageState>) => {
    pageState = { ...pageState, ...values };
  };
  const setField = (field: keyof Fields, value: string) => {
    pageState = {
      ...pageState,
      fields: { ...pageState.fields, [field]: value }
    };
  };
  const clearProblems = () => {
    loadFailure = '';
    saveMutation.dismiss();
    revokeAction.dismiss();
  };

  function consumeLocation(location: URL) {
    const sanitized = enrollment.consumeLocation(location);
    if (sanitized !== null) {
      clearProblems();
      const search = new URL(sanitized, location).search;
      void goto(resolve(`agents/grants${search}`), {
        replace: true,
        reset: false,
        state: page.state
      });
    }
  }
  onMount(() => consumeLocation(new URL(window.location.href)));

  async function loadServer(requested: string) {
    const owner = captureOwner();
    const epoch = (selectionEpoch += 1);
    const selection = { id: requested };
    saveMutation.reset();
    revokeAction.dismiss();
    enrollment.reset();
    loadFailure = '';
    pageState = { ...initialState(), selection };
    if (!requested) return;
    const loaded = await readResult(() => getServer(requested));
    if (!owner() || selectionEpoch !== epoch) return;
    if (!loaded.ok) {
      loadFailure = errorMessage(loaded.error);
      return;
    }
    patch({
      server: loaded.value,
      fields: {
        delegatedIssuer: loaded.value.delegation?.issuer ?? '',
        delegatedAudience: loaded.value.delegation?.audience ?? '',
        signingKey: '',
        entraIssuer: loaded.value.oauth?.entra_obo?.issuer ?? '',
        entraClientSecret: '',
        clientID: loaded.value.oauth?.client_id ?? '',
        audience: loaded.value.oauth?.audience ?? '',
        scopes: loaded.value.oauth?.scopes.join(' ') ?? '',
        authorizationEndpoint: loaded.value.oauth?.authorization_endpoint ?? '',
        tokenEndpoint: loaded.value.oauth?.token_endpoint ?? '',
        deviceEndpoint: loaded.value.oauth?.device_authorization_endpoint ?? '',
        keyID: ''
      }
    });
  }

  async function saveConfiguration() {
    const observed = pageState;
    if (!observed.server || working) return;
    const owner = captureOwner();
    const epoch = selectionEpoch;
    const active = () => owner() && selectionEpoch === epoch;
    const fields = observed.fields;
    clearProblems();
    await saveMutation.submit(
      {
        current: observed.server,
        input: {
          name: observed.server.name,
          endpoint: observed.server.endpoint,
          enabled: observed.server.enabled,
          delegation: fields.delegatedIssuer.trim()
            ? {
                issuer: fields.delegatedIssuer.trim(),
                audience: fields.delegatedAudience.trim()
              }
            : null,
          ...(fields.signingKey
            ? { delegation_private_key: fields.signingKey }
            : {}),
          ...(fields.entraClientSecret
            ? { entra_client_secret: fields.entraClientSecret }
            : {}),
          oauth: {
            client_id: fields.clientID.trim(),
            audience: fields.audience.trim(),
            scopes: fields.scopes.trim().split(/\s+/),
            ...(fields.entraIssuer.trim()
              ? { entra_obo: { issuer: fields.entraIssuer.trim() } }
              : {
                  authorization_endpoint: fields.authorizationEndpoint.trim()
                }),
            token_endpoint: fields.tokenEndpoint.trim(),
            ...(!fields.entraIssuer.trim() && fields.deviceEndpoint.trim()
              ? {
                  device_authorization_endpoint: fields.deviceEndpoint.trim()
                }
              : {})
          }
        }
      },
      (submission, requestId) =>
        saveServer(submission.current, submission.input, requestId),
      async (saved, current) => {
        if (!active() || !current()) return;
        patch({
          server: saved,
          fields: {
            ...pageState.fields,
            entraClientSecret:
              pageState.fields.entraClientSecret === fields.entraClientSecret
                ? ''
                : pageState.fields.entraClientSecret,
            signingKey:
              pageState.fields.signingKey === fields.signingKey
                ? ''
                : pageState.fields.signingKey
          }
        });
        notify('Personal authorization configuration saved');
        await client.invalidateQueries(
          { queryKey: agentKeys.servers() },
          { throwOnError: true }
        );
      },
      {
        failure: (cause, stage) =>
          stage === 'accept'
            ? `Write saved, but refreshing failed. ${errorMessage(cause)}`
            : errorMessage(cause)
      }
    );
  }

  async function startEnrollment() {
    if (!pageState.server || working) return;
    clearProblems();
    await enrollment.begin({
      kind: 'server',
      id: pageState.server.id,
      keyId: pageState.fields.keyID
    });
  }
  async function startAgentEnrollment() {
    if (working) return;
    clearProblems();
    await enrollment.begin({
      kind: 'agent',
      id: pageState.agentID,
      keyId: pageState.agentKeyID
    });
  }

  async function runEnrollment(action: () => Promise<void>) {
    clearProblems();
    await action();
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
          await client.invalidateQueries(
            { queryKey: agentKeys.grants() },
            { throwOnError: true }
          );
        }
      },
      {
        key: grantID,
        failure: (cause, stage) =>
          stage === 'accept'
            ? `Write saved, but refreshing failed. ${errorMessage(cause)}`
            : errorMessage(cause)
      }
    );
  }
</script>

<svelte:window
  onhashchange={() => consumeLocation(new URL(window.location.href))}
/>

<PageTitle title="Personal tool grants" />
<PageHeader
  title="My connections"
  description="Each connection is tied to one person and to the resource's authorization settings."
/>
<DelegationConsent />
{#if pageError}<p class="inline-problem" role="alert">
    {pageError}
  </p>{/if}
{#if grantView.handoffToken}
  <section class="card stack-card">
    <h2>Claim enrollment</h2>
    <p class="section-help">
      This one-use link binds enrollment to your signed-in account
    </p>
    <div class="page-actions">
      <button
        class="button button-primary"
        disabled={working}
        onclick={() => runEnrollment(enrollment.claim)}
      >
        Claim enrollment
      </button>
    </div>
  </section>
{/if}
{#if grantView.enrollmentID && !grantView.handoffToken && grantView.authorization?.state !== 'active'}
  <section class="card stack-card">
    <h2>Authorize personal access</h2>
    {#if grantView.callbackCode}
      <div class="page-actions">
        <button
          class="button button-primary"
          disabled={working}
          onclick={() => runEnrollment(enrollment.completeCallback)}
        >
          Complete authorization
        </button>
      </div>
    {:else if grantView.authorization?.device}
      <p>
        Enter <code>{grantView.authorization.device.user_code}</code> at
        <a
          href={grantView.authorization.device.verification_url}
          target="_blank"
          rel="noreferrer"
        >
          the authorization page
        </a>
      </p>
      <p class="section-help">
        Check again after {grantView.authorization.device.interval} seconds
      </p>
      <div class="page-actions">
        <button
          class="button button-primary"
          disabled={working}
          onclick={() => runEnrollment(enrollment.poll)}
        >
          Check device approval
        </button>
      </div>
    {:else if grantView.authorization?.authorization_url}
      <div class="page-actions">
        <a
          class="button button-primary"
          href={grantView.authorization.authorization_url}
        >
          Sign in upstream
        </a>
      </div>
    {:else}
      <div class="page-actions">
        <button
          class="button button-primary"
          disabled={working}
          onclick={() =>
            runEnrollment(() => enrollment.authorize('authorization_code'))}
        >
          Authorize in browser
        </button>
        <button
          class="button button-secondary"
          disabled={working}
          onclick={() =>
            runEnrollment(() => enrollment.authorize('device_code'))}
        >
          Use device authorization
        </button>
      </div>
    {/if}
  </section>
{/if}

{#if canManage}
  <GrantsServerAuthorization
    {pageState}
    servers={servers.data ?? []}
    {working}
    {setField}
    {loadServer}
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
        consumeLocation(
          new URL(
            new URL(grantView.enrollmentURL, window.location.href).hash,
            window.location.href
          )
        );
      }}
    >
      Continue personal enrollment
    </a>
  </div>{/if}
<GrantStanding {grants} {working} onRevoke={revoke} />

<style>
  .continue {
    margin-top: var(--space);
  }
</style>
