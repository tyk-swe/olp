<script lang="ts">
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Button from '#lib/components/Button.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { resolve } from '$app/paths';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import PublicationPanel from './PublicationPanel.svelte';
  import AggregateBudgetPanel from '#lib/features/budgets/AggregateBudgetPanel.svelte';
  import NamedLimitFields from '#lib/features/budgets/NamedLimitFields.svelte';
  import { namedLimitsError, namedLimitForm, namedLimitsInput } from '#lib/features/budgets/namedLimits.js';
  import ProjectAttributionBudgetsPanel from './ProjectAttributionBudgetsPanel.svelte';
  import ProjectPolicyEditor from './ProjectPolicyEditor.svelte';
  import GroupFields from '../route-groups/GroupFields.svelte';
  import { groupError, groupForm, groupInput } from '../route-groups/policy';
  import AttributionFields from '../attribution/AttributionFields.svelte';
  import { attributionError, attributionForm, attributionInput } from '../attribution/policy';
  import EndUserPolicyFields from '../end-users/PolicyFields.svelte';
  import { policyError, policyForm, policyInput } from '../end-users/policy';
  import { goto } from '$app/navigation';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Dialog from '#lib/components/Dialog.svelte';
  import Menu from '#lib/components/Menu.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import QueryView from '#lib/components/QueryView.svelte';
  import { errorMessage, isEtagMismatch } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    deleteProject,
    getProject,
    getProjectResource,
    putProjectResource,
    renameProject,
    type ProjectAttributionPolicy,
    type ProjectEndUserPolicy,
    type ProjectLimitTemplates
  } from './api';
  import {
    getProjectRouteGroups,
    projectKeys,
    type ProjectRouteGroups,
    projectQueries
  } from '#lib/domain/projects/api.js';
  import ProjectMembers from './ProjectMembers.svelte';

  const access = useRole();
  const projects = createQuery(projectQueries.memberships);
  let { projectId }: { projectId: string } = $props();
  const selected = $derived(projects.data?.find((project) => project.id === projectId));
  const queryClient = useQueryClient();
  const rename = useAction();
  const removal = useMutation();
  const canManage = $derived(access.allows('GET /api/v1/projects/{project_id}'));
  const detail = createQuery(() => ({
    queryKey: projectKeys.detail(projectId),
    enabled: canManage,
    queryFn: ({ signal }) => getProject(projectId, signal)
  }));

  let renaming = $state(false);
  let renameValue = $state('');

  const conflict = (error: unknown) =>
    isEtagMismatch(error) ? 'Someone else changed this project. Reload the page and try again.' : errorMessage(error);

  async function submitRename(event: SubmitEvent) {
    event.preventDefault();
    const project = detail.data;
    if (!project || rename.busy || !renameValue.trim()) return;
    await rename.run(
      () => renameProject(project, renameValue.trim()),
      async (_value, current) => {
        await queryClient.invalidateQueries({ queryKey: projectKeys.root });
        if (!current()) return;
        renaming = false;
        notify('Project renamed');
      },
      { failure: (cause) => conflict(cause) }
    );
  }

  async function remove() {
    const project = detail.data;
    if (!project) return;
    const confirmed = await confirmAction({
      title: `Delete ${project.name}?`,
      body: 'Only empty projects can be deleted. Move or delete its keys, routes and providers first.',
      confirmLabel: 'Delete project',
      danger: true
    });
    if (!confirmed) return;
    await removal.submit(
      project,
      (input, requestId) => deleteProject(input, requestId),
      async (_value, current) => {
        await queryClient.invalidateQueries({ queryKey: projectKeys.root });
        if (!current()) return;
        notify(`Deleted ${project.name}`);
        await goto(resolve('projects'));
      },
      { failure: (cause) => conflict(cause) }
    );
  }

  const editable = $derived(
    access.allows('PUT /api/v1/projects/{project_id}/end-user-policy') &&
      (access.globalScope || selected?.role === 'manager')
  );
</script>

<PageTitle title={selected?.name ?? 'Project'} />

<QueryView
  query={{
    isPending: projects.isPending,
    isError: projects.isLoadingError,
    error: projects.error,
    refetch: projects.refetch
  }}
  loading="Loading project…"
  errorTitle="Project didn’t load"
  failure={errorMessage(projects.error)}
  retryLabel="Try again"
  emptyWhen={!selected}
>
  {#snippet empty()}
    <EmptyState title="Project not found">
      This project may have been deleted or you may no longer have access to it.
      {#snippet action()}<a class="button button-secondary" href={resolve('projects')}> All projects </a>{/snippet}
    </EmptyState>
  {/snippet}
  {#if selected}
    <PageHeader title={selected.name} back={{ href: resolve('projects'), label: 'Projects' }}>
      {#snippet actions()}{#if detail.data}<Menu label="Project actions">
            {#if access.allows('PATCH /api/v1/projects/{project_id}')}<button
                type="button"
                onclick={() => {
                  renameValue = selected.name;
                  rename.reset();
                  removal.dismiss();
                  renaming = true;
                }}
              >
                Rename
              </button>{/if}
            {#if access.allows('DELETE /api/v1/projects/{project_id}')}<button
                type="button"
                class="danger"
                onclick={remove}
              >
                Delete project
              </button>{/if}
          </Menu>{/if}{/snippet}
      {#snippet meta()}<StatusBadge
          label={selected.role === 'manager' ? 'Manager' : 'Member'}
          tone="neutral"
        />{/snippet}
    </PageHeader>
    {#if (rename.error || removal.error) && !renaming}<Callout tone="danger">
        {rename.error || removal.error}
      </Callout>{/if}
    {#key selected.id}
      {#if detail.data}
        <section class="group" aria-labelledby="project-members">
          <h2 id="project-members">Members</h2>
          <ProjectMembers project={detail.data} />
        </section>
      {/if}
      <section class="group" aria-labelledby="project-access">
        <h2 id="project-access">Models and routes</h2>
        <PublicationPanel projectId={selected.id} />
        <ProjectPolicyEditor
          name="route groups"
          savedMessage="Route groups saved."
          queryKey={projectKeys.routeGroups(selected.id)}
          fetch={(signal) => getProjectRouteGroups(selected.id, signal)}
          save={(etag, input) =>
            putProjectResource<ProjectRouteGroups>('/api/v1/projects/{project_id}/route-groups', selected.id, etag, {
              groups: input
            })}
          toForm={(doc?: ProjectRouteGroups) => groupForm(doc?.groups)}
          toInput={groupInput}
          validate={groupError}
          fields={GroupFields}
          {editable}
        />
      </section>
      <section class="group" aria-labelledby="project-end-users">
        <h2 id="project-end-users">End users</h2>
        <ProjectPolicyEditor
          name="end-user policy"
          savedMessage="End-user policy saved."
          queryKey={projectKeys.endUserPolicy(selected.id)}
          fetch={(signal) =>
            getProjectResource<ProjectEndUserPolicy>(
              '/api/v1/projects/{project_id}/end-user-policy',
              selected.id,
              signal
            )}
          save={(etag, input) =>
            putProjectResource<ProjectEndUserPolicy>(
              '/api/v1/projects/{project_id}/end-user-policy',
              selected.id,
              etag,
              { policy: input }
            )}
          toForm={(doc?: ProjectEndUserPolicy) => policyForm(doc?.policy)}
          toInput={policyInput}
          validate={policyError}
          fields={EndUserPolicyFields}
          prefix={`project-${selected.id}-end-user`}
          {editable}
        />
        <ProjectPolicyEditor
          name="attribution policy"
          savedMessage="Attribution policy saved."
          queryKey={projectKeys.attributionPolicy(selected.id)}
          fetch={(signal) =>
            getProjectResource<ProjectAttributionPolicy>(
              '/api/v1/projects/{project_id}/attribution-policy',
              selected.id,
              signal
            )}
          save={(etag, input) =>
            putProjectResource<ProjectAttributionPolicy>(
              '/api/v1/projects/{project_id}/attribution-policy',
              selected.id,
              etag,
              { policy: input }
            )}
          toForm={(doc?: ProjectAttributionPolicy) => attributionForm(doc?.policy)}
          toInput={attributionInput}
          validate={attributionError}
          fields={AttributionFields}
          {editable}
        />
      </section>
      <section class="group" aria-labelledby="project-limits">
        <h2 id="project-limits">Spending limits</h2>
        <AggregateBudgetPanel projectId={selected.id} {editable} />
        <ProjectPolicyEditor
          name="limit templates"
          savedMessage="Limit templates saved."
          queryKey={projectKeys.limitTemplates(selected.id)}
          fetch={(signal) =>
            getProjectResource<ProjectLimitTemplates>(
              '/api/v1/projects/{project_id}/limit-templates',
              selected.id,
              signal
            )}
          save={(etag, input) =>
            putProjectResource<ProjectLimitTemplates>(
              '/api/v1/projects/{project_id}/limit-templates',
              selected.id,
              etag,
              { templates: input }
            )}
          toForm={(doc?: ProjectLimitTemplates) => namedLimitForm(doc?.templates)}
          toInput={namedLimitsInput}
          validate={(form) => namedLimitsError(form, 'template')}
          fields={NamedLimitFields}
          prefix={`project-${selected.id}-templates`}
          {editable}
        />
        <ProjectAttributionBudgetsPanel projectId={selected.id} {editable} />
      </section>
    {/key}
  {/if}
</QueryView>

{#if renaming}
  <Dialog title="Rename project" onClose={() => (renaming = false)}>
    {#snippet children(close)}
      <form class="dialog-form stack" onsubmit={submitRename}>
        <InputField
          label="Name"
          data-autofocus
          bind:value={renameValue}
          maxlength={100}
          required
          disabled={rename.busy}
        />
        <FormErrorSummary message={rename.error} />
        <div class="form-actions">
          <Button onclick={close}>Cancel</Button>
          <Button variant="primary" type="submit" disabled={rename.busy || !renameValue.trim()} aria-busy={rename.busy}>
            {rename.busy ? 'Saving…' : 'Save'}
          </Button>
        </div>
      </form>
    {/snippet}
  </Dialog>
{/if}

<style>
  .group {
    display: grid;
    gap: var(--space);
    margin-top: var(--space-section);
  }

  .group > h2 {
    font-size: var(--text-heading);
    font-weight: 600;
  }

  .group > :global(.card) {
    margin-top: 0;
  }

  .dialog-form .form-actions {
    justify-content: flex-end;
  }
</style>
