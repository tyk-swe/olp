<script lang="ts">
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import type { Snippet } from 'svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import { staticOptions } from '#lib/components/entityOptions.js';
  import FormField from '#lib/components/FormField.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import { slidingIndicator } from '#lib/components/indicator.js';
  import InputField from '#lib/components/InputField.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { publicationKeys, type PublicationKind } from '#lib/domain/publications/api.js';
  import { readResult } from '#lib/editing/result.js';
  import { listServers } from '#lib/features/agents/servers/serverApi.js';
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
  import { confirmProductionPromotion } from './promotionGuard.js';
  import {
    getRevision,
    listRevisions,
    type Publication,
    type Revision,
    type RevisionSummary
  } from './publicationApi.js';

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
    servers,
    draft = $bindable(),
    onWrite,
    onAbandon,
    onChooseServer,
    onSavePricing,
    onAddTool,
    onInspect,
    onPublicationUpdated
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
    servers: Awaited<ReturnType<typeof listServers>>;
    draft: PublicationEditorDraft;
    onWrite: (action: PublicationAction, revisionID?: string) => void;
    onAbandon: () => void;
    onChooseServer: () => void;
    onSavePricing: () => void;
    onAddTool: (name: string) => void;
    onInspect: (revisionID?: string) => void;
    onPublicationUpdated?: (updated: Publication) => void;
  } = $props();

  const formID = $props.id();

  type PromptTab = 'draft' | 'revisions' | 'metrics' | 'evaluations';
  const promptTabs: readonly { id: PromptTab; label: string }[] = [
    { id: 'draft', label: 'Draft' },
    { id: 'revisions', label: 'Revisions and rollout' },
    { id: 'metrics', label: 'Metrics' },
    { id: 'evaluations', label: 'Evaluations' }
  ];

  let activeTab = $state<PromptTab>('draft');
  const tabElements = $state<Partial<Record<PromptTab, HTMLButtonElement | null>>>({});
  let loadingRevisionID = $state('');
  let loadError = $state('');
  let showDiff = $state(false);

  const showPromptTabs = $derived(kind === 'prompts' && current !== null);
  const currentProjectName = $derived(
    current ? (projects.find((project) => project.id === current.project_id)?.name ?? current.project_id) : ''
  );

  $effect(() => {
    void kind;
    void current?.id;
    activeTab = 'draft';
    showDiff = false;
  });

  function selectTab(next: PromptTab, focus = false) {
    activeTab = next;
    if (focus) tabElements[next]?.focus();
  }

  function onTabKeydown(event: KeyboardEvent, index: number) {
    let nextIndex: number;
    if (event.key === 'ArrowRight') nextIndex = (index + 1) % promptTabs.length;
    else if (event.key === 'ArrowLeft') nextIndex = (index - 1 + promptTabs.length) % promptTabs.length;
    else if (event.key === 'Home') nextIndex = 0;
    else if (event.key === 'End') nextIndex = promptTabs.length - 1;
    else return;
    event.preventDefault();
    selectTab(promptTabs[nextIndex].id, true);
  }

  const revisionsQuery = createQuery(() => ({
    queryKey: publicationKeys.revisions(kind, current?.id ?? ''),
    queryFn: ({ signal }) => listRevisions(kind, current!.id, signal),
    enabled: Boolean(current),
    notifyOnChangeProps: 'all'
  }));

  const revisionList = $derived(revisionsQuery.data ?? []);
  const projectSource = staticOptions(() => projects.map((project) => ({ value: project.id, label: project.name })));
  const revisionSource = staticOptions(() =>
    revisionList.map((item) => {
      const tags = [item.current ? 'current' : '', ...item.labels].filter(Boolean);
      const label = tags.length ? `${item.id.slice(0, 8)} (${tags.join(', ')})` : item.id.slice(0, 8);
      return { value: item.id, label, detail: `${item.digest.slice(0, 12)} · ${formatDate(item.created_at)}` };
    })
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

  function changeProject() {
    draft = { ...draft, server: null, serverID: '', pricing: null, form: { ...draft.form, tools: [] } };
  }

  async function assignLabel(label: 'staging' | 'production', revisionID: string) {
    if (!current || busy || !canManage || !revisionID) return;
    const confirmed = await confirmProductionPromotion({
      label,
      publicationName: current.name,
      revisionId: revisionID
    });
    if (!confirmed) return;
    onWrite(label, revisionID);
  }

  async function loadIntoDraft(item: RevisionSummary) {
    if (!current || busy || !canManage || loadingRevisionID) return;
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
    if (!current || busy || !canManage) return;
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

{#snippet draftForm()}
  <form
    novalidate
    class="stack"
    id={formID}
    onsubmit={(event) => {
      event.preventDefault();
      void onWrite('save');
    }}
  >
    <fieldset class="stack" disabled={busy || !canManage}>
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
{/snippet}

{#snippet publishSection()}
  {#if current}
    <div class="stack">
      <h3>Publish</h3>
      <p class="section-help">
        Current revision: <code>{current.revision_id ?? 'Not published'}</code>
      </p>
      <div class="page-actions">
        <Button
          disabled={busy ||
            !canManage ||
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
  {/if}
{/snippet}

{#snippet revisionHistorySection(includePicker: boolean)}
  {#if current}
    <div class="stack">
      <div class="revisions-header">
        <h3>Revision history</h3>
        {#if kind === 'prompts' && revisionList.length > 0}
          <Button small onclick={() => (showDiff = !showDiff)}>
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
        emptyText="Publish this draft to record the first immutable revision."
        columns={['Revision', 'Created', 'Digest', 'Labels', { label: 'Actions', hidden: true }]}
      >
        {#snippet row(item)}
          <td><code>{item.id}</code></td>
          <td>
            {formatDate(item.created_at)}<br />
            <small class="revision-creator">By <code>{item.created_by}</code></small>
          </td>
          <td><code>{item.digest.slice(0, 12)}</code></td>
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
                  disabled={busy || !canManage || Boolean(loadingRevisionID)}
                  busy={loadingRevisionID === item.id}
                  srContext={item.id.slice(0, 8)}
                  onclick={() => loadIntoDraft(item)}
                >
                  Load into draft
                </Button>
                <Button
                  small
                  disabled={busy ||
                    !canManage ||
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
                    !canManage ||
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
        <PromptRevisionDiff publicationId={current.id} revisions={revisionList} {draftPrompt} />
      {/if}

      {#if includePicker}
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
            Inspect immutable revision
          </Button>
        </div>
      {/if}

      {#if inspected}
        <p class="section-help">
          Digest: <code>{inspected.digest}</code>, labels: {inspected.labels.join(', ') || 'none'}
        </p>
        <CodeBlock label="Inspected revision definition">{JSON.stringify(inspected.definition, null, 2)}</CodeBlock>
      {/if}
    </div>
  {/if}
{/snippet}

{#snippet draftFooter()}
  <div class="form-actions is-sticky">
    <Button variant="primary" type="submit" form={formID} disabled={busy || !canManage} busy={busyKey === 'save'}>
      Save draft
    </Button>
    {#if playgroundHref}
      <!-- eslint-disable-next-line svelte/no-navigation-without-resolve -->
      <a class="button" href={playgroundHref}>
        <NavIcon name="playground" size={15} />
        Open in Playground
      </a>
    {/if}
    <Button variant="quiet" disabled={busy} onclick={onAbandon}>Close</Button>
  </div>
{/snippet}

<section class="card stack-card" aria-label="Publication editor">
  {#if showPromptTabs && current}
    <div class="editor-header">
      <div class="editor-title">
        <h2>{current.name}</h2>
        <StatusBadge label={currentProjectName} />
      </div>
      {#if activeTab !== 'draft'}
        <Button variant="quiet" disabled={busy} onclick={onAbandon}>Close</Button>
      {/if}
    </div>

    <div class="editor-tabs" role="tablist" aria-label="Prompt editor sections" use:slidingIndicator={activeTab}>
      {#each promptTabs as tab, index (tab.id)}
        <button
          bind:this={tabElements[tab.id]}
          type="button"
          role="tab"
          id={`${formID}-tab-${tab.id}`}
          class="editor-tab"
          class:active={activeTab === tab.id}
          aria-selected={activeTab === tab.id}
          aria-controls={activeTab === tab.id ? `${formID}-panel` : undefined}
          tabindex={activeTab === tab.id ? 0 : -1}
          onclick={() => selectTab(tab.id)}
          onkeydown={(event) => onTabKeydown(event, index)}
        >
          <span>{tab.label}</span>
          {#if tab.id === 'draft' && unsaved}
            <span class="unsaved-dot" aria-hidden="true"></span>
            <span class="sr-only">(unsaved changes)</span>
          {/if}
        </button>
      {/each}
    </div>

    <div id={`${formID}-panel`} class="stack tab-panel" role="tabpanel" aria-labelledby={`${formID}-tab-${activeTab}`}>
      {#if activeTab === 'draft'}
        {@render draftForm()}
        {@render publishSection()}
        <Advanced label="Retire" defer={false}>
          <p class="section-help">Retiring revokes this publication and prevents further use.</p>
          <div class="page-actions">
            <Button
              variant="danger"
              disabled={busy || !canManage}
              busy={busyKey === 'retire'}
              onclick={retirePublication}
            >
              Retire publication
            </Button>
          </div>
        </Advanced>
        {@render status()}
        {@render draftFooter()}
      {:else if activeTab === 'revisions'}
        {@render status()}
        {#if unsaved}
          <p class="inline-status">Save draft edits before updating labels or traffic splits.</p>
        {/if}
        {@render revisionHistorySection(false)}
        <PromptLabelSplitPanel
          publication={current}
          revisions={revisionList}
          {canManage}
          disabled={busy || unsaved}
          onUpdated={(updated) => onPublicationUpdated?.(updated)}
        />
      {:else if activeTab === 'metrics'}
        {@render status()}
        {#if unsaved}
          <p class="inline-status">Save draft edits before promoting revisions.</p>
        {/if}
        <PromptRevisionMetrics
          publication={current}
          canManage={canManage && !busy && !unsaved}
          onUpdated={(updated) => onPublicationUpdated?.(updated)}
        />
      {:else}
        {@render status()}
        <PromptEvalPanel publication={current} revisions={revisionList} {canManage} />
      {/if}
    </div>
  {:else}
    <h2>{current ? 'Review publication' : 'New draft'}</h2>
    {@render draftForm()}
    {#if current}
      {@render publishSection()}
      {@render revisionHistorySection(true)}
      <div class="stack">
        <h3>Retire</h3>
        <div class="page-actions">
          <Button
            variant="danger"
            disabled={busy || !canManage}
            busy={busyKey === 'retire'}
            onclick={retirePublication}
          >
            Retire publication
          </Button>
        </div>
      </div>
    {/if}
    {@render status()}
    {@render draftFooter()}
  {/if}
</section>

<style>
  .editor-header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight);
  }
  .editor-title {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-tight);
  }
  .editor-title h2 {
    margin: 0;
  }
  .editor-tabs {
    position: relative;
    display: flex;
    gap: 1.25rem;
    border-bottom: 1px solid var(--border);
    overflow-x: auto;
    scrollbar-width: thin;
  }
  .editor-tabs:global([data-indicator])::after {
    content: '';
    position: absolute;
    bottom: 0;
    left: 0;
    width: 1px;
    height: 2px;
    background: var(--foreground);
    transform-origin: left;
    transform: translateX(var(--indicator-x, 0px)) scaleX(var(--indicator-w, 0));
  }
  .editor-tabs:global([data-indicator='sliding'])::after {
    transition: transform var(--duration-dialog) var(--ease-out);
  }
  .editor-tab {
    display: inline-flex;
    min-height: 2.5rem;
    align-items: center;
    gap: 0.375rem;
    padding: 0 0.125rem;
    border: 0;
    border-bottom: 2px solid transparent;
    background: transparent;
    color: var(--foreground-muted);
    font: inherit;
    font-size: var(--text-body-sm);
    font-weight: 500;
    white-space: nowrap;
    cursor: pointer;
    outline-offset: -2px;
  }
  .editor-tab.active {
    color: var(--foreground);
    border-bottom-color: var(--foreground);
  }
  .editor-tabs:global([data-indicator]) .editor-tab.active {
    border-bottom-color: transparent;
  }
  @media (hover: hover) {
    .editor-tab:hover {
      color: var(--foreground);
    }
  }
  @media (pointer: coarse) {
    .editor-tab {
      min-height: var(--control-height-touch);
    }
  }
  @media (forced-colors: active) {
    .editor-tabs::after {
      display: none;
    }
    .editor-tab.active,
    .editor-tabs:global([data-indicator]) .editor-tab.active {
      outline: 2px solid Highlight;
      outline-offset: -2px;
    }
  }
  .unsaved-dot {
    width: 0.4375rem;
    height: 0.4375rem;
    border-radius: var(--radius-pill);
    background: var(--warning);
    flex-shrink: 0;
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
