<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { authLifecycle } from '#lib/session/lifecycle.js';
  import {
    confirmDiscardChanges,
    guardUnsavedChanges
  } from '#lib/editing/unsavedChanges.js';
  import Advanced from '#lib/components/Advanced.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import CodeManagement from './CodeManagement.svelte';
  import CodeDiagnostics from './CodeDiagnostics.svelte';
  import {
    codeSections,
    isManagementSection,
    type CodeSection
  } from './sections';

  let gatewayURL = $state(globalThis.location?.origin ?? '');
  const access = useRole();
  const principal = $derived(
    access.user ? authLifecycle.principalPartition(access.user) : ''
  );
  const readable = $derived(access.allows('GET /api/v1/code/accounts'));
  const projects = createQuery(() => ({
    ...projectQueries.memberships(),
    enabled: readable
  }));
  let projectId = $state('');
  let draftDirty = $state(false);
  guardUnsavedChanges(() => draftDirty);
  function changeProject(event: Event) {
    const select = event.currentTarget as HTMLSelectElement;
    if (select.value === projectId) return;
    if (confirmDiscardChanges(draftDirty)) {
      draftDirty = false;
      projectId = select.value;
    } else select.value = projectId;
  }
  let tab = $state<CodeSection>('accounts');
  let sectionPicker = $state<HTMLElement>();
  function changeSection(value: string) {
    const section = codeSections.find((item) => item.id === value)?.id;
    if (!section || section === tab) return;
    if (confirmDiscardChanges(draftDirty)) {
      draftDirty = false;
      tab = section;
      return;
    }
    const selected = sectionPicker?.querySelector<HTMLInputElement>(
      `input[value="${tab}"]`
    );
    if (!selected) return;
    selected.checked = true;
    selected.focus();
  }
  $effect(() => {
    if (
      projects.data &&
      !projects.data.some((project) => project.id === projectId)
    )
      projectId = projects.data[0]?.id ?? '';
  });
  const allowed = $derived(
    access.allows('POST /api/v1/code/accounts') &&
      (access.globalScope ||
        projects.data?.some(
          (project) => project.id === projectId && project.role === 'manager'
        )) === true
  );
</script>

<PageTitle title="Code mode" />
<PageHeader
  title="Code mode"
  description="Point coding tools like subscription-based assistants at an OLP route. Requests keep their native models and conversations, and paid targets need pricing and a spend limit."
/>
<div class="code-mode">
  {#if !readable}
    <EmptyState title="Nothing here for your role">
      Ask an operator for access to code mode.
    </EmptyState>
  {:else if projects.isPending}
    <Skeleton label="Loading projects…" rows={3} />
  {:else if projects.isLoadingError}
    <Callout tone="danger" title="Projects could not be loaded">
      Check your connection and try again.
      {#snippet actions()}<button
          class="button button-secondary"
          type="button"
          onclick={() => projects.refetch()}
        >
          Try again
        </button>{/snippet}
    </Callout>
  {:else if !projects.data?.length}
    <EmptyState title="No projects yet">
      Code mode accounts, pools and routes belong to a project. Create a project
      first.
    </EmptyState>
  {:else}
    <div class="setup">
      <div class="form-field">
        <label for="code-project">Project</label><select
          id="code-project"
          value={projectId}
          onchange={changeProject}
        >
          {#each projects.data as project (project.id)}<option
              value={project.id}
            >
              {project.name}
            </option>{/each}
        </select>
      </div>
      <Advanced label="Gateway address">
        <div class="form-field">
          <label for="code-gateway-url">Public gateway URL</label>
          <input id="code-gateway-url" type="url" bind:value={gatewayURL} />
          <small>
            Change this when the gateway is served from a different address than
            this console. Client setup snippets use it.
          </small>
        </div>
      </Advanced>
    </div>
    <div bind:this={sectionPicker}>
      <SegmentedRadioGroup
        label="Code mode sections"
        name="code-section"
        value={tab}
        items={codeSections.map((item) => ({
          value: item.id,
          label: item.label
        }))}
        onChange={changeSection}
      />
    </div>
    {#if projectId}
      {#key `${principal}:${projectId}:${tab}`}
        {#if isManagementSection(tab)}
          <CodeManagement
            {projectId}
            kind={tab}
            {allowed}
            {gatewayURL}
            onDraftChange={(dirty) => (draftDirty = dirty)}
          />
        {:else}<CodeDiagnostics {projectId} kind={tab} {allowed} />{/if}
      {/key}
    {/if}
  {/if}
</div>

<style>
  .code-mode {
    display: grid;
    gap: 1.5rem;
  }
  .setup {
    display: grid;
    gap: 1rem;
    max-width: 32rem;
  }
</style>
