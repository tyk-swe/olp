<script lang="ts">
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Button from '#lib/components/Button.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Dialog from '#lib/components/Dialog.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { createProject } from './api';
  import { projectKeys } from '#lib/domain/projects/projectKeys.js';
  import { projectQueries } from '#lib/domain/projects/queries.js';

  const access = useRole();
  const queryClient = useQueryClient();
  const creation = useMutation();
  const projects = createQuery(projectQueries.memberships);
  const canCreate = $derived(access.allows('POST /api/v1/projects'));

  let creating = $state(false);
  let name = $state('');

  function startCreate() {
    name = '';
    creation.dismiss();
    creating = true;
  }

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    if (!name.trim()) return;
    await creation.submit(name, createProject, async (project) => {
      await queryClient.invalidateQueries({ queryKey: projectKeys.root });
      creating = false;
      notify(`Created ${project.name}`);
      await goto(resolve(`projects/${project.id}`));
    });
  }
</script>

<PageTitle title="Projects" />

<PageHeader title="Projects" description="Projects group API keys, routes and limits for a team or app">
  {#snippet actions()}{#if canCreate}<Button variant="primary" onclick={startCreate}>New project</Button>{/if}{/snippet}
</PageHeader>

{#snippet emptyAction()}
  {#if canCreate}<Button variant="primary" onclick={startCreate}>New project</Button>{/if}
{/snippet}

<QueryTable
  query={projects}
  rows={projects.data}
  key={(project) => project.id}
  label="Projects"
  loading="Loading projects…"
  errorTitle="Projects didn’t load"
  retryLabel="Try again"
  busy={false}
  emptyTitle="No projects yet"
  emptyText={canCreate
    ? 'Create a project to give a team its own keys, routes and limits.'
    : 'Ask an owner to add you to a project.'}
  {emptyAction}
  columns={['Name', 'Your role']}
>
  {#snippet row(project)}
    <td>
      <a class="table-link" href={resolve(`projects/${project.id}`)}>
        <strong>{project.name}</strong>
      </a>
    </td>
    <td>
      <StatusBadge label={project.role === 'manager' ? 'Manager' : 'Viewer'} tone="neutral" />
    </td>
  {/snippet}
</QueryTable>

{#if creating}
  <Dialog title="New project" onClose={() => (creating = false)}>
    {#snippet children(close)}
      <form class="dialog-form stack" onsubmit={submit}>
        <InputField label="Name" data-autofocus bind:value={name} maxlength={100} required disabled={creation.busy} />
        <FormErrorSummary message={creation.error} />
        <div class="form-actions">
          <Button onclick={close}>Cancel</Button>
          <Button variant="primary" type="submit" disabled={creation.busy || !name.trim()} aria-busy={creation.busy}>
            {creation.busy ? 'Creating…' : 'Create project'}
          </Button>
        </div>
      </form>
    {/snippet}
  </Dialog>
{/if}

<style>
  .dialog-form .form-actions {
    justify-content: flex-end;
  }
</style>
