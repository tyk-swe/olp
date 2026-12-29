<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import QueryError from '#lib/components/QueryError.svelte';
  import { errorMessage } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { holds } from '#lib/session/authorization.js';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import ExportSinksPanel from './ExportSinksPanel.svelte';
  import CapturePoliciesPanel from './CapturePoliciesPanel.svelte';

  let { view }: { view: 'telemetry' | 'capture' } = $props();
  const access = useRole();
  const globalScope = $derived(access.user?.access_scope === 'global');
  const ownerOnly = $derived(access.user?.role === 'owner' && globalScope);
  const canManageInstallation = $derived(globalScope && holds(access.user, 'settings'));
  const canManageProjects = $derived(
    access.allows(
      view === 'telemetry' ? 'POST /api/v1/observability/sinks' : 'POST /api/v1/observability/capture-policies'
    )
  );
  const memberships = createQuery(() => ({ ...projectQueries.memberships(), notifyOnChangeProps: 'all' }));
  const writableProjects = $derived((memberships.data ?? []).filter((m) => m.role === 'manager').map((m) => m.id));

  function canMutate(resourceProject: string | null | undefined) {
    if (resourceProject == null) return canManageInstallation;
    return canManageProjects && writableProjects.includes(resourceProject);
  }
</script>

{#if memberships.isError}
  <QueryError
    query={memberships}
    title="Project edit permissions didn’t load"
    message={`Project edit controls are unavailable until project memberships load. ${errorMessage(memberships.error)}`}
  />
{/if}

{#if view === 'telemetry'}
  <ExportSinksPanel {canManageInstallation} {canManageProjects} {canMutate} memberships={memberships.data ?? []} />
{:else}
  <CapturePoliciesPanel
    {canManageInstallation}
    {canManageProjects}
    {canMutate}
    {ownerOnly}
    memberships={memberships.data ?? []}
  />
{/if}
