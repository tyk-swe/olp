<script lang="ts">
  import type { Snippet } from 'svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { confirmDiscardChanges, guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
  import { authLifecycle } from '#lib/session/lifecycle.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import SectionLayout from '#lib/shell/SectionLayout.svelte';
  import { setCodeModeContext } from './codeModeState.svelte';
  import { readStoredGatewayURL, saveStoredGatewayURL } from './inventory';

  let { children }: { children: Snippet } = $props();

  const access = useRole();
  const principal = $derived(access.user ? authLifecycle.principalPartition(access.user) : '');
  const readable = $derived(access.allows('GET /api/v1/code/routes') || access.allows('GET /api/v1/code/accounts'));
  const projects = createQuery(() => ({ ...projectQueries.memberships(), enabled: readable }));

  let projectId = $state('');
  let draftDirty = $state(false);
  let gatewayURL = $state(readStoredGatewayURL());

  guardUnsavedChanges(() => draftDirty);

  const requestedProject = $derived(
    page.url.pathname.endsWith('/activity') ? page.url.searchParams.get('project_id') : null
  );
  $effect(() => {
    if (requestedProject && projects.data?.some((project) => project.id === requestedProject)) {
      projectId = requestedProject;
      return;
    }
    if (projects.data && !projects.data.some((project) => project.id === projectId)) {
      projectId = projects.data[0]?.id ?? '';
    }
  });

  const currentProject = $derived(projects.data?.find((project) => project.id === projectId));
  const allowed = $derived(
    access.allows('POST /api/v1/code/accounts') && (access.globalScope || currentProject?.role === 'manager') === true
  );

  async function changeProject(event: Event) {
    const select = event.currentTarget as HTMLSelectElement;
    const nextProjectId = select.value;
    if (nextProjectId === projectId) return;
    if (draftDirty) {
      select.value = projectId;
      if (!(await confirmDiscardChanges(true))) return;
    }
    draftDirty = false;
    if (requestedProject) {
      void goto(resolve(`code-mode/activity?project_id=${nextProjectId}`), { replace: true });
    } else {
      projectId = nextProjectId;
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
    }
  });
</script>

<SectionLayout>
  <div class="code-mode">
    {#if !readable}
      <EmptyState title="Nothing here for your role">
        Your current role does not include permission to view Code Mode resources.
      </EmptyState>
    {:else if projects.isPending}
      <Skeleton label="Loading projects…" rows={3} />
    {:else if projects.isLoadingError}
      <QueryError
        query={projects}
        title="Projects could not be loaded"
        message="Check your connection and try again."
        retryLabel="Try again"
      />
    {:else if !projects.data?.length}
      <EmptyState title="No projects yet">Create a project first.</EmptyState>
    {:else}
      {#if projects.data.length > 1}
        <div class="project-bar">
          <label for="code-project">Project</label>
          <SelectField
            inline
            id="code-project"
            label="Project"
            value={projectId}
            onchange={changeProject}
            options={projects.data.map((project) => ({ value: project.id, label: project.name }))}
          />
        </div>
      {/if}
      {#if projectId}
        {#key `${principal}:${projectId}`}
          {@render children()}
        {/key}
      {/if}
    {/if}
  </div>
</SectionLayout>

<style>
  .code-mode {
    display: grid;
    gap: 0.75rem;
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

  .project-bar :global(select) {
    width: auto;
    min-width: 14rem;
  }
</style>
