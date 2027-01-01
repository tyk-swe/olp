<script lang="ts">
  import { restoreFocusAfterUnmount } from '#lib/a11y/focusHandoff.js';
  import PublicationEditor from './PublicationEditor.svelte';
  import PublicationList from './PublicationList.svelte';
  import PromptCollectionSidebar from './PromptCollectionSidebar.svelte';
  import PromptShareDialog from './PromptShareDialog.svelte';
  import PromptForkDialog from './PromptForkDialog.svelte';
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import { readResult } from '#lib/editing/result.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { organizationQueries } from '#lib/domain/organizations/api.js';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import {
    listPrompts,
    listPublications,
    type PromptScope,
    type PublicationKind,
    publicationQueries,
    publicationKeys
  } from '#lib/domain/publications/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import {
    executePublication,
    getPublication,
    getRevision,
    type Publication,
    type PublicationReceipt,
    type Revision
  } from './publicationApi.js';
  import { getServer, saveServer } from '#lib/features/agents/servers/serverApi.js';
  import { agentKeys } from '#lib/features/agents/queries.js';
  import { agentQueries } from '#lib/features/agents/queries.js';
  import {
    publicationCommand,
    publicationDraft,
    publicationForm,
    publicationInput,
    toolPin,
    type PublicationAction
  } from './form.js';
  import { serverPricingForm, serverPricingInput } from '#lib/features/agents/servers/serverPricing.js';

  const access = useRole();
  const client = useQueryClient();
  let { kind }: { kind: PublicationKind } = $props();

  const EMPTY: Record<PublicationKind, string> = {
    toolsets: 'No toolsets yet',
    agents: 'No agents yet',
    prompts: 'No prompts yet'
  };
  let current = $state<Publication | null>(null);
  let draft = $state(publicationDraft());
  let editor = $state(false);
  let selectedScope = $state<PromptScope>('all');
  let selectedCollectionId = $state('');
  let shareDialogOpen = $state(false);
  let forkDialogOpen = $state(false);
  let forkRevisionId = $state('');
  const pubMutation = useMutation();
  const pricingMutation = useMutation();
  const readAction = useAction();
  const busy = $derived(readAction.busy || pubMutation.busy || pricingMutation.busy);
  const error = $derived(pubMutation.error || pricingMutation.error || readAction.error);
  let pendingReceipt = $state<PublicationReceipt | null>(null);
  let inspected = $state<Revision | null>(null);
  let epoch = 0;
  const captureOwner = usePrincipalLifetime(() => {
    epoch += 1;
    current = null;
    draft = publicationDraft();
    inspected = null;
    editor = false;
    pendingReceipt = null;
    selectedScope = 'all';
    selectedCollectionId = '';
    shareDialogOpen = false;
    forkDialogOpen = false;
    forkRevisionId = '';
  });
  const items = createQuery(() => ({
    queryKey:
      kind === 'prompts'
        ? ([
            ...publicationKeys.prompts({ scope: selectedScope, collectionId: selectedCollectionId || undefined })
          ] as readonly unknown[])
        : ([...publicationKeys.list(kind)] as readonly unknown[]),
    queryFn: ({ signal }) =>
      kind === 'prompts'
        ? listPrompts({ scope: selectedScope, collectionId: selectedCollectionId || undefined }, signal)
        : listPublications(kind, signal)
  }));
  const projects = createQuery(projectQueries.memberships);
  const collections = createQuery(() => ({
    ...publicationQueries.collections(),
    enabled: kind === 'prompts',
    notifyOnChangeProps: 'all'
  }));
  const allProjects = createQuery(() => ({
    ...projectQueries.all(),
    enabled: kind === 'prompts' && shareDialogOpen && access.allows('GET /api/v1/projects'),
    notifyOnChangeProps: 'all'
  }));
  const organizations = createQuery(() => ({
    ...organizationQueries.all(),
    enabled: kind === 'prompts' && shareDialogOpen && access.allows('GET /api/v1/organizations'),
    notifyOnChangeProps: 'all'
  }));
  const servers = createQuery(() => ({ ...agentQueries.servers(), enabled: kind === 'toolsets' }));
  const canManage = $derived(access.allows('POST /api/v1/toolsets'));
  const canPrice = $derived(access.allows('PUT /api/v1/mcp-servers/{server_id}'));
  const canTrust = $derived(access.user?.operations.includes('access') && access.globalScope);
  const managedProjects = $derived(
    (projects.data ?? []).filter((project) => access.globalScope || project.role === 'manager')
  );
  const managedProjectIds = $derived(managedProjects.map((project) => project.id));
  const shareTargetProjects = $derived(
    allProjects.data && allProjects.data.length > 0 ? allProjects.data : (projects.data ?? [])
  );
  const canFork = $derived(
    kind === 'prompts' && access.allows('POST /api/v1/prompts/{publication_id}/fork') && managedProjects.length > 0
  );
  const canShareCurrent = $derived(
    kind === 'prompts' &&
      Boolean(current) &&
      !current?.shared &&
      access.allows('POST /api/v1/prompts/{publication_id}/shares') &&
      Boolean(current && managedProjectIds.includes(current.project_id))
  );
  const isPromptFiltered = $derived(kind === 'prompts' && (selectedScope !== 'all' || Boolean(selectedCollectionId)));
  const emptyListTitle = $derived.by(() => {
    if (kind !== 'prompts') return EMPTY[kind];
    if (selectedScope === 'shared') return 'No shared prompts yet';
    if (selectedCollectionId) return 'No prompts in this collection';
    return EMPTY.prompts;
  });
  const emptyListDescription = $derived.by(() => {
    if (kind !== 'prompts') return undefined;
    if (selectedScope === 'shared') {
      return 'Prompts shared read-only with your projects or organizations will appear here.';
    }
    if (selectedCollectionId) {
      return 'Assign a prompt to this collection from the prompt editor or create a new prompt.';
    }
    return undefined;
  });
  const unsaved = $derived(
    current !== null &&
      !current.shared &&
      JSON.stringify(publicationInput(kind, draft.form)) !==
        JSON.stringify(publicationInput(kind, publicationForm(current)))
  );

  guardUnsavedChanges(() => unsaved);

  const busyKey = $derived(pubMutation.key || pricingMutation.key || readAction.key);

  function clearErrors() {
    pubMutation.dismiss();
    pricingMutation.dismiss();
    readAction.dismiss();
  }

  let editorTrigger: HTMLButtonElement | undefined;

  function abandon(origin?: HTMLButtonElement) {
    if (origin) void restoreFocusAfterUnmount(editorTrigger, { origin });
    editorTrigger = undefined;
    epoch += 1;
    pubMutation.reset();
    pricingMutation.reset();
    readAction.reset();
    draft = publicationDraft();
    editor = false;
    current = null;
    inspected = null;
    pendingReceipt = null;
    shareDialogOpen = false;
    forkDialogOpen = false;
    forkRevisionId = '';
  }

  async function edit(trigger: HTMLButtonElement, id?: string) {
    abandon();
    editorTrigger = trigger;
    const version = epoch;
    await readAction.run(
      () => (id ? getPublication(kind, id) : Promise.resolve(null)),
      (value) => {
        if (version !== epoch) return;
        current = value;
        const next = publicationDraft(value);
        draft = value
          ? next
          : {
              ...next,
              form: { ...next.form, project: projects.data?.[0]?.id ?? '', collectionId: selectedCollectionId }
            };
        editor = true;
      },
      { key: id ? `open:${id}` : 'create' }
    );
  }

  async function chooseServer() {
    draft = { ...draft, server: null, pricing: null };
    const selected = draft.serverID;
    const version = epoch;
    const isCurrent = captureOwner();
    if (!selected) return;
    const result = await readResult(() => getServer(selected));
    if (!result.ok) {
      if (isCurrent() && version === epoch) readAction.check(formProblem(errorMessage(result.error)));
      return;
    }
    if (isCurrent() && version === epoch && selected === draft.serverID) {
      draft = { ...draft, server: result.value, pricing: serverPricingForm(result.value) };
    }
  }

  async function savePricing() {
    const observed = draft.server;
    const currentPricing = draft.pricing;
    if (!observed || !currentPricing || busy) return;
    const version = epoch;
    clearErrors();
    const pricingResult = serverPricingInput(observed, currentPricing);
    if (!pricingResult.ok) {
      pricingMutation.check(formProblem(pricingResult.message));
      return;
    }
    const input = pricingResult.input;
    await pricingMutation.submit(
      { action: 'server-pricing', observed, input },
      (submission, requestId) => saveServer(submission.observed, submission.input, requestId),
      async (result, live) => {
        if (!live() || version !== epoch) return;
        draft = { ...draft, server: result, pricing: serverPricingForm(result), serverID: result.id };
        notify(
          'Server pricing and limits saved. Republish toolsets to pin new prices, and limits apply to the server now.'
        );
        await client.invalidateQueries({ queryKey: agentKeys.servers() }, { throwOnError: true });
      },
      { key: 'pricing', acceptPrefix: 'Write saved, but refreshing failed.' }
    );
  }

  async function addTool(name: string) {
    if (!draft.server) return;
    const version = epoch;
    const isCurrent = captureOwner();
    const pinned = draft.server;
    const result = await readResult(() => toolPin(pinned, name));
    if (!result.ok) {
      if (isCurrent() && version === epoch) readAction.check(formProblem(errorMessage(result.error)));
      return;
    }
    const pinnedResult = result.value;
    if (!pinnedResult.ok) {
      if (isCurrent() && version === epoch) readAction.check(formProblem(pinnedResult.message));
      return;
    }
    const pin = pinnedResult.pin;
    if (isCurrent() && version === epoch && !draft.form.tools.some((tool) => tool.alias === pin.alias)) {
      draft = { ...draft, form: { ...draft.form, tools: [...draft.form.tools, pin] } };
    }
  }

  async function inspect(revisionID?: string) {
    if (!current || busy) return;
    const version = epoch;
    const id = current.id;
    const revision = revisionID ?? draft.revisionID;
    if (!revision) return;
    draft = { ...draft, revisionID: revision };
    await readAction.run(
      () => getRevision(kind, id, revision),
      (value) => {
        if (version === epoch && revision === draft.revisionID) inspected = value;
      },
      { key: `inspect:${revision}` }
    );
  }

  async function retryRefresh() {
    const receipt = pendingReceipt;
    if (!receipt || busy) return;
    const version = epoch;
    clearErrors();
    await readAction.run(
      () => client.invalidateQueries({ queryKey: publicationKeys.root }, { throwOnError: true }),
      () => {
        if (version === epoch) pendingReceipt = null;
      },
      { key: 'refresh', failure: (cause) => `Write saved, but refreshing failed. ${errorMessage(cause)}` }
    );
  }

  async function write(action: PublicationAction, revisionID?: string) {
    if (busy) return;
    const targetRevision = revisionID ?? draft.revisionID;
    const compiled = publicationCommand({
      kind,
      current,
      action,
      form: draft.form,
      credential: draft.credential,
      entraClientSecret: draft.entraClientSecret,
      removeCredential: draft.removeCredential,
      revision: targetRevision
    });
    if (!compiled.ok) {
      pubMutation.check(formProblem(compiled.message));
      return;
    }
    const version = epoch;
    clearErrors();
    const key = revisionID ? `${action}:${revisionID}` : action;
    await pubMutation.submit(
      compiled.command,
      executePublication,
      async (receipt, live) => {
        if (!live() || version !== epoch) return;
        const updated = receipt.kind === 'updated' ? receipt.publication : null;
        current = updated;
        inspected = null;
        if (updated) {
          const next = publicationDraft(updated);
          draft = {
            ...draft,
            credential: '',
            entraClientSecret: '',
            removeCredential: false,
            form: next.form,
            revisionID: action === 'staging' || action === 'production' ? targetRevision : next.revisionID
          };
        } else {
          draft = { ...draft, credential: '', entraClientSecret: '', removeCredential: false };
          editor = false;
        }
        notify(receipt.notice);
        pendingReceipt = receipt;
        await client.invalidateQueries({ queryKey: publicationKeys.root }, { throwOnError: true });
        if (live() && version === epoch) pendingReceipt = null;
      },
      { key, acceptPrefix: 'Write saved, but refreshing failed.' }
    );
  }

  async function handleCollectionsChanged(deletedId?: string) {
    if (deletedId && selectedCollectionId === deletedId) {
      selectedCollectionId = '';
    }
    await client.invalidateQueries({ queryKey: publicationKeys.root });
  }

  async function handleForked(forked: Publication) {
    selectedScope = 'all';
    selectedCollectionId = forked.collection_id ?? '';
    current = forked;
    draft = publicationDraft(forked);
    inspected = null;
    editor = true;
    await client.invalidateQueries({ queryKey: publicationKeys.root });
  }
</script>

{#snippet problem()}
  <FormErrorSummary message={error} />
  {#if pendingReceipt}
    <Button disabled={busy} busy={busyKey === 'refresh'} onclick={retryRefresh}>Retry refresh</Button>
  {/if}
{/snippet}

{#if !editor}{@render problem()}{/if}

{#if kind === 'prompts'}
  <div class="prompt-library-layout">
    <PromptCollectionSidebar
      collections={collections.data ?? []}
      projects={projects.data ?? []}
      {managedProjectIds}
      {canManage}
      {selectedScope}
      {selectedCollectionId}
      onSelectAll={() => {
        selectedScope = 'all';
        selectedCollectionId = '';
      }}
      onSelectShared={() => {
        selectedScope = 'shared';
        selectedCollectionId = '';
      }}
      onSelectCollection={(collectionId) => {
        selectedScope = 'all';
        selectedCollectionId = collectionId;
      }}
      onChanged={handleCollectionsChanged}
    />
    <div class="prompt-library-main">
      <PublicationList
        {kind}
        {busy}
        {busyKey}
        canCreate={canManage}
        list={items}
        projects={projects.data ?? []}
        collections={collections.data ?? []}
        filtering={isPromptFiltered}
        emptyTitle={emptyListTitle}
        emptyDescription={emptyListDescription}
        onCreate={edit}
        onOpen={edit}
      />
    </div>
  </div>
{:else}
  <PublicationList
    {kind}
    {busy}
    {busyKey}
    canCreate={canManage && (kind !== 'agents' || !!canTrust)}
    list={items}
    projects={projects.data ?? []}
    emptyTitle={EMPTY[kind]}
    onCreate={edit}
    onOpen={edit}
  />
{/if}

{#if editor}
  <PublicationEditor
    {kind}
    {current}
    {busy}
    {busyKey}
    {canManage}
    {canPrice}
    {canTrust}
    {unsaved}
    {inspected}
    status={problem}
    projects={projects.data ?? []}
    collections={collections.data ?? []}
    servers={servers.data ?? []}
    canShare={canShareCurrent}
    {canFork}
    bind:draft
    onWrite={write}
    onAbandon={abandon}
    onChooseServer={chooseServer}
    onSavePricing={savePricing}
    onAddTool={addTool}
    onInspect={inspect}
    onShare={() => (shareDialogOpen = true)}
    onFork={(revisionId) => {
      forkRevisionId = revisionId ?? '';
      forkDialogOpen = true;
    }}
    onPublicationUpdated={(updated) => {
      if (current?.id !== updated.id) return;
      current = updated;
      inspected = null;
      void client.invalidateQueries({ queryKey: publicationKeys.root });
    }}
  />
{/if}

{#if shareDialogOpen && current && kind === 'prompts'}
  <PromptShareDialog
    publication={current}
    projects={shareTargetProjects}
    organizations={organizations.data ?? []}
    onClose={() => (shareDialogOpen = false)}
  />
{/if}

{#if forkDialogOpen && current && kind === 'prompts'}
  <PromptForkDialog
    publication={current}
    revisionId={forkRevisionId}
    {managedProjects}
    collections={collections.data ?? []}
    onForked={handleForked}
    onClose={() => (forkDialogOpen = false)}
  />
{/if}

<style>
  .prompt-library-layout {
    display: grid;
    grid-template-columns: minmax(13rem, 16rem) minmax(0, 1fr);
    gap: 1rem;
    align-items: start;
  }
  .prompt-library-main {
    min-width: 0;
  }
  @media (max-width: 820px) {
    .prompt-library-layout {
      grid-template-columns: 1fr;
    }
  }
</style>
