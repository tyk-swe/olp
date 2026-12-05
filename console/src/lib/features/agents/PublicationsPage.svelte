<script lang="ts">
  import PublicationEditor from './PublicationEditor.svelte';
  import PublicationList from './PublicationList.svelte';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import { readResult } from '#lib/editing/result.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import type { PublicationKind } from '#lib/domain/publications/api.js';
  import { publicationQueries } from '#lib/domain/publications/queries.js';
  import { publicationKeys } from '#lib/domain/publications/publicationKeys.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';

  import {
    executePublication,
    getPublication,
    getRevision,
    type Publication,
    type PublicationReceipt,
    type Revision
  } from './publicationApi';
  import {
    getServer,
    listServers,
    saveServer,
    type MCPServer
  } from './serverApi';
  import { agentKeys } from './agentKeys';
  import {
    publicationCommand,
    publicationForm,
    publicationInput,
    serverPricingForm,
    serverPricingInput,
    toolPin,
    type PublicationAction,
    type ServerPricingForm
  } from './form';

  const access = useRole();
  const client = useQueryClient();
  let { kind }: { kind: PublicationKind } = $props();

  const EMPTY: Record<PublicationKind, { title: string; body: string }> = {
    toolsets: {
      title: 'No toolsets yet',
      body: 'A toolset bundles MCP tools so routes and agents can use them together.'
    },
    agents: {
      title: 'No agents yet',
      body: 'Publish an agent so other agents and API keys can delegate work to it.'
    },
    prompts: {
      title: 'No prompts yet',
      body: 'Publish a prompt so it can be reused by name.'
    }
  };
  let current = $state<Publication | null>(null);
  let form = $state(publicationForm());
  let editor = $state(false);
  const pubMutation = useMutation();
  const pricingMutation = useMutation();
  const readAction = useAction();
  const busy = $derived(
    readAction.busy || pubMutation.busy || pricingMutation.busy
  );
  const error = $derived(
    pubMutation.error || pricingMutation.error || readAction.error
  );
  let pendingReceipt = $state<PublicationReceipt | null>(null);
  let credential = $state('');
  let entraClientSecret = $state('');
  let removeCredential = $state(false);
  let serverID = $state('');
  let server = $state<MCPServer | null>(null);
  let pricing = $state<ServerPricingForm | null>(null);
  let revisionID = $state('');
  let inspected = $state<Revision | null>(null);
  let confirmRetire = $state(false);
  let epoch = 0;
  const captureOwner = usePrincipalLifetime(() => {
    epoch += 1;
    credential = '';
    entraClientSecret = '';
    removeCredential = false;
    current = null;
    form = publicationForm();
    inspected = null;
    server = null;
    pricing = null;
    editor = false;
    pendingReceipt = null;
  });
  const items = createQuery(() => publicationQueries.list(kind));
  const projects = createQuery(projectQueries.memberships);
  const servers = createQuery(() => ({
    queryKey: agentKeys.servers(),
    queryFn: ({ signal }) => listServers(signal),
    enabled: kind === 'toolsets'
  }));
  const canManage = $derived(access.allows('POST /api/v1/toolsets'));
  const canPrice = $derived(
    access.allows('PUT /api/v1/mcp-servers/{server_id}')
  );
  const canTrust = $derived(
    access.user?.operations.includes('access') && access.globalScope
  );
  const unsaved = $derived(
    current !== null &&
      JSON.stringify(publicationInput(kind, form)) !==
        JSON.stringify(publicationInput(kind, publicationForm(current)))
  );

  guardUnsavedChanges(() => unsaved);

  function clearErrors() {
    pubMutation.dismiss();
    pricingMutation.dismiss();
    readAction.dismiss();
  }

  function abandon() {
    epoch += 1;
    pubMutation.reset();
    pricingMutation.reset();
    readAction.reset();
    credential = '';
    entraClientSecret = '';
    removeCredential = false;
    editor = false;
    current = null;
    inspected = null;
    server = null;
    pricing = null;
    serverID = '';
    confirmRetire = false;
    pendingReceipt = null;
  }
  async function edit(id?: string) {
    abandon();
    const version = epoch;
    await readAction.run(
      () => (id ? getPublication(kind, id) : Promise.resolve(null)),
      (value) => {
        if (version !== epoch) return;
        current = value;
        form = publicationForm(value);
        if (!value) form.project = projects.data?.[0]?.id ?? '';
        revisionID = value?.revision_id ?? '';
        editor = true;
      },
      { key: 'edit' }
    );
  }
  async function chooseServer() {
    server = null;
    pricing = null;
    const selected = serverID;
    const version = epoch;
    const isCurrent = captureOwner();
    if (!selected) return;
    const result = await readResult(() => getServer(selected));
    if (!result.ok) {
      if (isCurrent() && version === epoch)
        readAction.check(formProblem(errorMessage(result.error)));
      return;
    }
    if (isCurrent() && version === epoch && selected === serverID) {
      server = result.value;
      pricing = serverPricingForm(result.value);
    }
  }
  async function savePricing() {
    if (!server || !pricing || busy) return;
    const version = epoch;
    const observed = server;
    const draft = pricing;
    clearErrors();
    const pricingResult = serverPricingInput(observed, draft);
    if (!pricingResult.ok) {
      pricingMutation.check(formProblem(pricingResult.message));
      return;
    }
    const input = pricingResult.input;
    await pricingMutation.submit(
      { action: 'server-pricing', observed, input },
      (submission, requestId) =>
        saveServer(submission.observed, submission.input, requestId),
      async (result, live) => {
        if (!live() || version !== epoch) return;
        server = result;
        pricing = serverPricingForm(result);
        serverID = result.id;
        notify(
          'Server pricing and limits saved. Republish toolsets to pin new prices, and limits apply to the server now.'
        );
        await client.invalidateQueries(
          { queryKey: agentKeys.servers() },
          { throwOnError: true }
        );
      },
      {
        key: 'pricing',
        failure: (cause, stage) =>
          stage === 'accept'
            ? `Write saved, but refreshing failed. ${errorMessage(cause)}`
            : errorMessage(cause)
      }
    );
  }
  async function addTool(name: string) {
    if (!server) return;
    const version = epoch;
    const isCurrent = captureOwner();
    const pinned = server;
    const result = await readResult(() => toolPin(pinned, name));
    if (!result.ok) {
      if (isCurrent() && version === epoch)
        readAction.check(formProblem(errorMessage(result.error)));
      return;
    }
    const pinnedResult = result.value;
    if (!pinnedResult.ok) {
      if (isCurrent() && version === epoch)
        readAction.check(formProblem(pinnedResult.message));
      return;
    }
    const pin = pinnedResult.pin;
    if (
      isCurrent() &&
      version === epoch &&
      !form.tools.some((tool) => tool.alias === pin.alias)
    )
      form.tools = [...form.tools, pin];
  }
  async function inspect() {
    if (!current) return;
    const version = epoch;
    const isCurrent = captureOwner();
    const id = current.id;
    const revision = revisionID;
    const result = await readResult(() => getRevision(kind, id, revision));
    if (!result.ok) {
      if (isCurrent() && version === epoch)
        readAction.check(formProblem(errorMessage(result.error)));
      return;
    }
    if (isCurrent() && version === epoch && revision === revisionID)
      inspected = result.value;
  }
  async function retryRefresh() {
    const receipt = pendingReceipt;
    if (!receipt || busy) return;
    const version = epoch;
    clearErrors();
    await readAction.run(
      () =>
        client.invalidateQueries(
          { queryKey: publicationKeys.root },
          { throwOnError: true }
        ),
      () => {
        if (version === epoch) pendingReceipt = null;
      },
      {
        key: 'refresh',
        failure: (cause) =>
          `Write saved, but refreshing failed. ${errorMessage(cause)}`
      }
    );
  }
  async function write(action: PublicationAction) {
    if (busy) return;
    const compiled = publicationCommand({
      kind,
      current,
      action,
      form,
      credential,
      entraClientSecret,
      removeCredential,
      revision: revisionID
    });
    if (!compiled.ok) {
      pubMutation.check(formProblem(compiled.message));
      return;
    }
    const version = epoch;
    clearErrors();
    await pubMutation.submit(
      compiled.command,
      executePublication,
      async (receipt, live) => {
        if (!live() || version !== epoch) return;
        credential = '';
        entraClientSecret = '';
        removeCredential = false;
        current = receipt.kind === 'updated' ? receipt.publication : null;
        inspected = null;
        confirmRetire = false;
        if (current) {
          form = publicationForm(current);
          revisionID = current.revision_id ?? '';
        } else editor = false;
        notify(receipt.notice);
        pendingReceipt = receipt;
        await client.invalidateQueries(
          { queryKey: publicationKeys.root },
          { throwOnError: true }
        );
        if (live() && version === epoch) pendingReceipt = null;
      },
      {
        key: 'publication',
        failure: (cause, stage) =>
          stage === 'accept'
            ? `Write saved, but refreshing failed. ${errorMessage(cause)}`
            : errorMessage(cause)
      }
    );
  }
</script>

{#snippet problem()}
  {#if error}<p class="inline-problem" role="alert">{error}</p>{/if}
  {#if pendingReceipt}
    <button
      class="button button-secondary"
      type="button"
      disabled={busy}
      onclick={retryRefresh}
    >
      Retry refresh
    </button>
  {/if}
{/snippet}

{#if !editor}{@render problem()}{/if}
<PublicationList
  {kind}
  {busy}
  canCreate={canManage && (kind !== 'agents' || !!canTrust)}
  list={items}
  projects={projects.data ?? []}
  emptyCopy={EMPTY[kind]}
  onCreate={() => edit()}
  onOpen={edit}
/>

{#if editor}
  <PublicationEditor
    {kind}
    {current}
    {busy}
    {canManage}
    {canPrice}
    {canTrust}
    {unsaved}
    {revisionID}
    {inspected}
    status={problem}
    projects={projects.data ?? []}
    servers={servers.data ?? []}
    bind:form
    bind:server
    bind:serverID
    bind:pricing
    bind:credential
    bind:removeCredential
    bind:entraClientSecret
    bind:confirmRetire
    onWrite={write}
    onAbandon={abandon}
    onChooseServer={chooseServer}
    onSavePricing={savePricing}
    onAddTool={addTool}
    onInspect={inspect}
  />
{/if}
