<script lang="ts">
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import type { Snippet } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import EntityName from '#lib/components/EntityName.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import { staticOptions } from '#lib/components/entityOptions.js';
  import FormField from '#lib/components/FormField.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import TruncatedValue from '#lib/components/TruncatedValue.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { userLookup } from '#lib/domain/entityLookup.svelte.js';
  import { publicationKeys, type PromptCollection, type PublicationKind } from '#lib/domain/publications/api.js';
  import { readResult } from '#lib/editing/result.js';
  import { listServers } from '#lib/features/agents/servers/serverApi.js';
  import MCPConnectPanel from '#lib/features/agents/MCPConnectPanel.svelte';
  import { buildPlaygroundReplayHref } from '#lib/features/playground/playgroundParams.js';
  import { formatDate } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import PromptEvalPanel from './PromptEvalPanel.svelte';
  import PromptLabelSplitPanel from './PromptLabelSplitPanel.svelte';
  import PromptRevisionMetrics from './PromptRevisionMetrics.svelte';
  import PromptRevisionDiff from './PromptRevisionDiff.svelte';
  import PublicationPromptFields from './PublicationPromptFields.svelte';
  import PublicationTools from './PublicationTools.svelte';
  import PublicationTrustFields from './PublicationTrustFields.svelte';
  import { publicationForm, publicationInput, type PublicationAction, type PublicationEditorDraft } from './form.js';
  import {
    getRevision,
    listRevisions,
    type Publication,
    type Revision,
    type RevisionSummary
  } from './publicationApi.js';
  import { formatRevisionHeading } from './revisionFormat.js';
  import { buildPromptRenderCurl } from './renderCurl.js';

  let {
    kind,
    current,
    busy,
    busyKey = '',
    canPrice,
    canManage,
    canTrust,
    unsaved,
    inspected,
    status,
    projects,
    collections = [],
    servers,
    canShare = false,
    canFork = false,
    draft = $bindable(),
    onWrite,
    onAbandon,
    onChooseServer,
    onSavePricing,
    onAddTool,
    onInspect,
    onPublicationUpdated,
    onShare,
    onFork
  }: {
    kind: PublicationKind;
    current: Publication | null;
    busy: boolean;
    busyKey?: string;
    canPrice: boolean;
    canManage: boolean;
    canTrust: boolean | undefined;
    unsaved: boolean;
    inspected: Revision | null;
    status: Snippet;
    projects: readonly { id: string; name: string }[];
    collections?: readonly PromptCollection[];
    servers: Awaited<ReturnType<typeof listServers>>;
    canShare?: boolean;
    canFork?: boolean;
    draft: PublicationEditorDraft;
    onWrite: (action: PublicationAction, revisionID?: string) => void;
    onAbandon: (origin: HTMLButtonElement) => void;
    onChooseServer: () => void;
    onSavePricing: () => void;
    onAddTool: (name: string) => void;
    onInspect: (revisionID?: string) => void;
    onPublicationUpdated?: (updated: Publication) => void;
    onShare?: () => void;
    onFork?: (revisionID?: string) => void;
  } = $props();

  const formID = $props.id();
  const diffPanelId = `${formID}-diff`;

  let loadingRevisionID = $state('');
  let loadError = $state('');
  let showDiff = $state(false);

  const revisionsQuery = createQuery(() => ({
    queryKey: publicationKeys.revisions(kind, current?.id ?? ''),
    queryFn: ({ signal }) => listRevisions(kind, current!.id, signal),
    enabled: Boolean(current),
    notifyOnChangeProps: 'all'
  }));
  const users = userLookup(() => Boolean(current));

  const revisionList = $derived(revisionsQuery.data ?? []);
  const isSharedReadOnly = $derived(Boolean(current?.shared));
  const effectiveCanManage = $derived(canManage && !isSharedReadOnly);
  const projectSource = staticOptions(() => projects.map((project) => ({ value: project.id, label: project.name })));
  const collectionSource = staticOptions(() =>
    collections
      .filter((item) => item.project_id === draft.form.project)
      .map((item) => ({ value: item.id, label: item.name }))
  );
  const revisionSource = staticOptions(() =>
    revisionList.map((item) => ({
      value: item.id,
      label: formatRevisionHeading(item),
      detail: `${item.digest.slice(0, 12)} · ${formatDate(item.created_at)}`
    }))
  );
  const draftPrompt = $derived(kind === 'prompts' ? publicationInput('prompts', draft.form).prompt : undefined);
  const playgroundHref = $derived(
    kind === 'prompts' && current
      ? buildPlaygroundReplayHref(resolve('playground'), {
          prompt: current.id,
          revision: draft.revisionID || undefined
        })
      : ''
  );
  const renderTarget = $derived.by((): { revisionId?: string; label?: 'production' | 'staging' } => {
    if (draft.revisionID) return { revisionId: draft.revisionID };
    if (current?.labels?.production?.length) return { label: 'production' };
    if (current?.labels?.staging?.length) return { label: 'staging' };
    if (current?.revision_id) return { revisionId: current.revision_id };
    if (revisionList[0]?.id) return { revisionId: revisionList[0].id };
    return {};
  });
  // Placeholders must match the rendered revision, not the editable draft.
  const renderRevisionID = $derived(
    renderTarget.revisionId ??
      revisionList.find((item) => renderTarget.label && item.labels.includes(renderTarget.label))?.id ??
      ''
  );
  const renderRevisionQuery = createQuery(() => ({
    queryKey: publicationKeys.revision(kind, current?.id ?? '', renderRevisionID),
    queryFn: ({ signal }) => getRevision(kind, current!.id, renderRevisionID, signal),
    enabled: kind === 'prompts' && Boolean(current && renderRevisionID),
    notifyOnChangeProps: 'all'
  }));
  const renderCurlSnippet = $derived(
    kind === 'prompts' && current && renderRevisionQuery.data
      ? buildPromptRenderCurl({
          publicationId: current.id,
          ...renderTarget,
          format: 'canonical',
          variableSchema: renderRevisionQuery.data.definition.prompt?.variable_schema,
          origin:
            typeof window !== 'undefined' && window.location?.origin && window.location.origin !== 'null'
              ? window.location.origin
              : undefined
        })
      : ''
  );

  function changeProject() {
    draft = {
      ...draft,
      server: null,
      serverID: '',
      pricing: null,
      form: { ...draft.form, collectionId: '', tools: [] }
    };
  }

  async function assignLabel(label: 'staging' | 'production', revisionID: string) {
    if (!current || busy || !effectiveCanManage || !revisionID) return;
    if (label === 'production') {
      const confirmed = await confirmAction({
        title: `Set production to ${revisionID.slice(0, 8)}?`,
        body: `This moves the live production label for ${current.name} to revision ${revisionID}.`,
        confirmLabel: 'Set production',
        danger: true
      });
      if (!confirmed) return;
    }
    onWrite(label, revisionID);
  }

  async function loadIntoDraft(item: RevisionSummary) {
    if (!current || busy || !effectiveCanManage || loadingRevisionID) return;
    loadingRevisionID = item.id;
    loadError = '';
    const result = await readResult(() => getRevision(kind, current.id, item.id));
    loadingRevisionID = '';
    if (!result.ok) {
      loadError = errorMessage(result.error);
      return;
    }
    draft.form = publicationForm({ ...current, draft: result.value.definition });
    draft.revisionID = item.id;
    notify(`Loaded revision ${item.id.slice(0, 8)} into draft. Save draft to persist changes.`);
  }

  async function retirePublication() {
    if (!current || busy || !effectiveCanManage) return;
    const confirmed = await confirmAction({
      title: `Retire ${current.name}?`,
      body: 'Retiring revokes this publication and prevents further use.',
      confirmLabel: 'Retire publication',
      danger: true
    });
    if (!confirmed) return;
    onWrite('retire');
  }
</script>

<section class="card stack-card" aria-label="Publication editor">
  <div class="editor-heading">
    <h2>{current ? 'Review publication' : 'New draft'}</h2>
    {#if isSharedReadOnly}
      <StatusBadge label="Shared · read-only" tone="accent" />
    {/if}
  </div>
  {#if isSharedReadOnly}
    <Callout tone="info" title="Shared prompt (read-only)">
      This prompt is shared with your project or organization. You can inspect revisions or fork it into one of your
      projects to make edits.
    </Callout>
  {/if}
  {#if current?.source_publication_id}
    <p class="section-help">
      Forked from prompt <code>{current.source_publication_id}</code>{#if current.source_revision_id}
        (revision <code>{current.source_revision_id}</code>){/if}.
    </p>
  {/if}
  <form
    novalidate
    class="stack"
    id={formID}
    onsubmit={(event) => {
      event.preventDefault();
      if (!effectiveCanManage) return;
      void onWrite('save');
    }}
  >
    <fieldset class="stack" disabled={busy || !effectiveCanManage}>
      <FormRequiredLegend />
      <InputField label="Name" required bind:value={draft.form.name} />
      <FormField label="Project" required>
        {#snippet control(attributes)}
          <EntityPicker
            {...attributes}
            source={projectSource}
            emptyLabel="Choose a project"
            disabled={!!current}
            bind:value={draft.form.project}
            onchange={changeProject}
          />
        {/snippet}
      </FormField>
      {#if kind === 'prompts' && !isSharedReadOnly}
        <FormField label="Collection">
          {#snippet control(attributes)}
            <EntityPicker
              {...attributes}
              source={collectionSource}
              emptyLabel="Uncategorized"
              disabled={busy || !effectiveCanManage || !draft.form.project}
              bind:value={draft.form.collectionId}
            />
          {/snippet}
        </FormField>
      {/if}

      {#if kind === 'toolsets'}
        <PublicationTools
          bind:form={draft.form}
          bind:server={draft.server}
          bind:serverID={draft.serverID}
          bind:pricing={draft.pricing}
          {servers}
          {busy}
          {busyKey}
          {canPrice}
          {onChooseServer}
          {onSavePricing}
          {onAddTool}
        />
      {:else if kind === 'prompts'}
        <PublicationPromptFields bind:form={draft.form} />
      {:else}
        <PublicationTrustFields
          bind:form={draft.form}
          {canTrust}
          showRequiredLegend={false}
          bind:credential={draft.credential}
          bind:removeCredential={draft.removeCredential}
          bind:entraClientSecret={draft.entraClientSecret}
        />
      {/if}
    </fieldset>
  </form>
  {#if current}
    <div class="stack">
      <h3>Publish</h3>
      <p class="section-help">
        Current revision: <code>{current.revision_id ?? 'Not published'}</code>
      </p>
      <div class="page-actions">
        <Button
          disabled={busy ||
            !effectiveCanManage ||
            unsaved ||
            !!draft.credential ||
            !!draft.entraClientSecret ||
            draft.removeCredential}
          busy={busyKey === 'publish'}
          onclick={() => onWrite('publish')}
        >
          Publish saved draft
        </Button>
      </div>
      {#if unsaved}<p class="inline-status">Save edits before publishing or updating labels.</p>{/if}
    </div>
    <div class="stack">
      <div class="revisions-header">
        <h3>Revision history</h3>
        {#if kind === 'prompts' && revisionList.length > 0}
          <Button
            small
            aria-expanded={showDiff}
            aria-controls={showDiff ? diffPanelId : undefined}
            onclick={() => (showDiff = !showDiff)}
          >
            {showDiff ? 'Hide compare' : 'Compare revisions'}
          </Button>
        {/if}
      </div>

      {#if loadError}
        <p class="inline-status" role="alert">{loadError}</p>
      {/if}

      <QueryTable
        query={revisionsQuery}
        rows={revisionsQuery.data}
        key={(item) => item.id}
        label="Revision history"
        loading="Loading revision history…"
        keepOnRefreshError
        emptyTitle="No published revisions yet"
        emptyText="Publish this draft to record the first revision."
        columns={['Revision', 'Created', 'Digest', 'Labels', { label: 'Actions', hidden: true }]}
      >
        {#snippet row(item)}
          <td>
            <TruncatedValue value={item.id} display={item.id.slice(0, 8)} label="Revision ID" mono />
          </td>
          <td>
            {formatDate(item.created_at)}
            {#if item.created_by}
              <br />
              <small class="revision-creator">
                By
                {#if users.name(item.created_by)}
                  <EntityName id={item.created_by} lookup={users} inline />
                {:else}
                  <TruncatedValue
                    value={item.created_by}
                    display={item.created_by.slice(0, 8)}
                    label="Creator ID"
                    mono
                  />
                {/if}
              </small>
            {/if}
          </td>
          <td>
            <TruncatedValue value={item.digest} display={item.digest.slice(0, 12)} label="Revision digest" mono />
          </td>
          <td>
            <div class="badge-group">
              {#if item.current}
                <StatusBadge label="current" tone="accent" />
              {/if}
              {#if item.labels.includes('staging')}
                <StatusBadge
                  label={item.label_weights?.staging ? `staging ${item.label_weights.staging}%` : 'staging'}
                  tone="warning"
                />
              {/if}
              {#if item.labels.includes('production')}
                <StatusBadge
                  label={item.label_weights?.production ? `production ${item.label_weights.production}%` : 'production'}
                  tone="success"
                />
              {/if}
              {#if !item.current && item.labels.length === 0}
                <span class="revision-creator">—</span>
              {/if}
            </div>
          </td>
          <td>
            <div class="row-actions">
              <Button
                small
                disabled={busy}
                busy={busyKey === `inspect:${item.id}`}
                srContext={item.id.slice(0, 8)}
                onclick={() => onInspect(item.id)}
              >
                Inspect
              </Button>
              {#if kind === 'prompts'}
                <Button
                  small
                  disabled={busy || !effectiveCanManage || Boolean(loadingRevisionID)}
                  busy={loadingRevisionID === item.id}
                  srContext={item.id.slice(0, 8)}
                  onclick={() => loadIntoDraft(item)}
                >
                  Load into draft
                </Button>
                <Button
                  small
                  disabled={busy ||
                    !effectiveCanManage ||
                    unsaved ||
                    (item.labels.includes('staging') && (item.label_weights?.staging ?? 100) === 100)}
                  busy={busyKey === `staging:${item.id}`}
                  srContext={item.id.slice(0, 8)}
                  onclick={() => assignLabel('staging', item.id)}
                >
                  Set staging
                </Button>
                <Button
                  small
                  disabled={busy ||
                    !effectiveCanManage ||
                    unsaved ||
                    (item.labels.includes('production') && (item.label_weights?.production ?? 100) === 100)}
                  busy={busyKey === `production:${item.id}`}
                  srContext={item.id.slice(0, 8)}
                  onclick={() => assignLabel('production', item.id)}
                >
                  Set production
                </Button>
              {/if}
            </div>
          </td>
        {/snippet}
      </QueryTable>

      {#if kind === 'prompts' && showDiff && revisionList.length > 0}
        <PromptRevisionDiff id={diffPanelId} publicationId={current.id} revisions={revisionList} {draftPrompt} />
      {/if}

      <FormField label="Selected revision">
        {#snippet control(attributes)}
          <EntityPicker
            {...attributes}
            source={revisionSource}
            emptyLabel="Choose a revision"
            disabled={busy}
            bind:value={draft.revisionID}
          />
        {/snippet}
      </FormField>
      <div class="page-actions">
        <Button
          disabled={busy || !draft.revisionID}
          busy={busyKey === 'inspect' || busyKey === `inspect:${draft.revisionID}`}
          onclick={() => onInspect(draft.revisionID)}
        >
          Inspect revision
        </Button>
        {#if kind === 'prompts'}
          <Button
            disabled={busy || !effectiveCanManage || !draft.revisionID || unsaved}
            busy={busyKey === 'staging' || busyKey === `staging:${draft.revisionID}`}
            onclick={() => assignLabel('staging', draft.revisionID)}
          >
            Set staging
          </Button>
          <Button
            disabled={busy || !effectiveCanManage || !draft.revisionID || unsaved}
            busy={busyKey === 'production' || busyKey === `production:${draft.revisionID}`}
            onclick={() => assignLabel('production', draft.revisionID)}
          >
            Set production
          </Button>
        {/if}
      </div>
      {#if inspected}
        <p class="section-help">
          Digest: <code>{inspected.digest}</code>, labels: {inspected.labels.join(', ') || 'none'}
        </p>
        <CodeBlock label="Inspected revision definition">{JSON.stringify(inspected.definition, null, 2)}</CodeBlock>
      {/if}
    </div>
    {#if kind === 'prompts'}
      <PromptLabelSplitPanel
        publication={current}
        revisions={revisionList}
        canManage={effectiveCanManage}
        disabled={busy || unsaved}
        onUpdated={(updated) => onPublicationUpdated?.(updated)}
      />
      {#key current.id}
        <PromptRevisionMetrics
          publication={current}
          canManage={effectiveCanManage && !busy && !unsaved}
          onUpdated={(updated) => onPublicationUpdated?.(updated)}
        />
        <PromptEvalPanel publication={current} revisions={revisionList} canManage={effectiveCanManage} />
      {/key}
    {:else if kind === 'toolsets' && current.revision_id && !current.retired}
      <div class="stack">
        <MCPConnectPanel heading="Connect MCP clients" toolsetId={current.id} serverName={current.name} />
      </div>
    {/if}
    <div class="stack">
      <h3>Retire</h3>
      <div class="page-actions">
        <Button
          variant="danger"
          disabled={busy || !effectiveCanManage}
          busy={busyKey === 'retire'}
          onclick={retirePublication}
        >
          Retire publication
        </Button>
      </div>
    </div>
  {/if}
  {@render status()}
  <div class="form-actions is-sticky">
    <Button
      variant="primary"
      type="submit"
      form={formID}
      disabled={busy || !effectiveCanManage}
      busy={busyKey === 'save'}
    >
      Save draft
    </Button>
    {#if kind === 'prompts' && current && canShare && !isSharedReadOnly && onShare}
      <Button disabled={busy} busy={busyKey === 'share'} onclick={onShare}>Share</Button>
    {/if}
    {#if kind === 'prompts' && current && canFork && onFork}
      <Button
        variant={isSharedReadOnly ? 'primary' : 'secondary'}
        disabled={busy}
        busy={busyKey === 'fork'}
        onclick={() => onFork(draft.revisionID || undefined)}
      >
        Fork
      </Button>
    {/if}
    {#if playgroundHref}
      <!-- eslint-disable-next-line svelte/no-navigation-without-resolve -->
      <a class="button" href={playgroundHref}>
        <NavIcon name="playground" size={15} />
        Open in Playground
      </a>
    {/if}
    {#if renderCurlSnippet}
      <CopyButton value={renderCurlSnippet} label="Copy Render cURL" copiedLabel="Copied cURL" class="button" />
    {/if}
    <Button variant="quiet" disabled={busy} onclick={(event) => onAbandon(event.currentTarget)}>Close</Button>
  </div>
</section>

<style>
  .editor-heading {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
  }
  .editor-heading h2 {
    margin: 0;
  }
  .revisions-header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight);
  }
  .revisions-header h3 {
    margin: 0;
  }
  .revision-creator {
    color: var(--foreground-muted);
  }
  .badge-group,
  .row-actions {
    display: flex;
    flex-wrap: wrap;
    gap: 0.375rem;
  }
</style>
