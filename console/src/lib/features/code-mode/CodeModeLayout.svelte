<script lang="ts">
  import type { Snippet } from 'svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import {
    confirmDiscardChanges,
    guardUnsavedChanges
  } from '#lib/editing/unsavedChanges.js';
  import { authLifecycle } from '#lib/session/lifecycle.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import SectionLayout from '#lib/shell/SectionLayout.svelte';
  import CodeSetupWizard from './CodeSetupWizard.svelte';
  import { setCodeModeContext } from './codeModeState.svelte';
  import { readStoredGatewayURL, saveStoredGatewayURL } from './inventory';

  let { children }: { children: Snippet } = $props();

  const access = useRole();
  const principal = $derived(
    access.user ? authLifecycle.principalPartition(access.user) : ''
  );
  const readable = $derived(
    access.allows('GET /api/v1/code/routes') ||
      access.allows('GET /api/v1/code/accounts')
  );
  const projects = createQuery(() => ({
    ...projectQueries.memberships(),
    enabled: readable
  }));

  let projectId = $state('');
  let draftDirty = $state(false);
  let gatewayURL = $state(readStoredGatewayURL());
  let quickSetupOpen = $state(false);

  guardUnsavedChanges(() => draftDirty);

  $effect(() => {
    if (
      projects.data &&
      !projects.data.some((project) => project.id === projectId)
    ) {
      projectId = projects.data[0]?.id ?? '';
    }
  });

  const currentProject = $derived(
    projects.data?.find((project) => project.id === projectId)
  );
  const allowed = $derived(
    access.allows('POST /api/v1/code/accounts') &&
      (access.globalScope || currentProject?.role === 'manager') === true
  );

  function changeProject(event: Event) {
    const select = event.currentTarget as HTMLSelectElement;
    if (select.value === projectId) return;
    if (confirmDiscardChanges(draftDirty)) {
      draftDirty = false;
      projectId = select.value;
    } else {
      select.value = projectId;
    }
  }

  function setGatewayURL(value: string) {
    gatewayURL = value;
    saveStoredGatewayURL(value);
  }

  setCodeModeContext({
    get projectId() {
      return projectId;
    },
    get projectName() {
      return currentProject?.name ?? '';
    },
    get allowed() {
      return allowed;
    },
    get principal() {
      return principal;
    },
    get gatewayURL() {
      return gatewayURL;
    },
    setGatewayURL,
    setDraftDirty(dirty) {
      draftDirty = dirty;
    },
    openQuickSetup() {
      if (allowed && projectId) quickSetupOpen = true;
    }
  });
</script>

<SectionLayout>
  {#snippet actions()}
    {#if allowed && projectId}
      <button
        type="button"
        class="button button-primary"
        onclick={() => (quickSetupOpen = true)}
      >
        Quick setup
      </button>
    {/if}
  {/snippet}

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
        {#snippet actions()}
          <button
            class="button button-secondary"
            type="button"
            onclick={() => projects.refetch()}
          >
            Try again
          </button>
        {/snippet}
      </Callout>
    {:else if !projects.data?.length}
      <EmptyState title="No projects yet">
        Code mode accounts, pools and routes belong to a project. Create a
        project first.
      </EmptyState>
    {:else}
      {#if projects.data.length > 1}
        <div class="project-bar">
          <label for="code-project">Project</label>
          <select id="code-project" value={projectId} onchange={changeProject}>
            {#each projects.data as project (project.id)}
              <option value={project.id}>{project.name}</option>
            {/each}
          </select>
        </div>
      {/if}
      {#if projectId}
        {#key `${principal}:${projectId}`}
          {@render children()}
        {/key}
      {/if}
    {/if}
  </div>

  {#if quickSetupOpen && projectId}
    <CodeSetupWizard
      {projectId}
      {gatewayURL}
      onGatewayURLChange={setGatewayURL}
      onClose={() => (quickSetupOpen = false)}
    />
  {/if}
</SectionLayout>

<style>
  .code-mode {
    display: grid;
    gap: 1.25rem;
  }

  .project-bar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.625rem;
  }

  .project-bar label {
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
    font-weight: 500;
  }

  .project-bar select {
    width: auto;
    min-width: 14rem;
  }
</style>
