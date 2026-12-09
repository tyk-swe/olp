<script lang="ts">
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import Button from '#lib/components/Button.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import { useMutationIntents } from '#lib/editing/mutationIntent.svelte.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import QueryView from '#lib/components/QueryView.svelte';
  import MemberList from './MemberList.svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { stateLabel } from '#lib/format.js';
  import { confirmAction } from '#lib/components/confirm.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { projectKeys } from '#lib/domain/projects/projectKeys.js';
  import type { Organization } from '#lib/domain/organizations/api.js';
  import { organizationKeys } from '#lib/domain/organizations/organizationKeys.js';
  import { organizationQueries } from '#lib/domain/organizations/queries.js';
  import AggregateBudgetPanel from '#lib/features/budgets/AggregateBudgetPanel.svelte';
  import * as api from './api';

  const write = useAction();
  const intents = useMutationIntents();

  const access = useRole();
  const client = useQueryClient();
  let selected = $state('');
  let projectId = $state('');
  let name = $state('');
  let newName = $state('');
  let projectName = $state('');
  let renameProject = $state('');
  const organizations = createQuery(() => organizationQueries.all());
  const organization = $derived(organizations.data?.find((o) => o.id === selected));
  const members = createQuery(() => ({
    queryKey: organizationKeys.members(selected),
    enabled: !!selected,
    queryFn: ({ signal }) => api.organizationMembers(selected, signal)
  }));
  const projects = createQuery(() => ({
    queryKey: organizationKeys.projects(selected),
    enabled: !!selected,
    queryFn: ({ signal }) => api.organizationProjects(selected, signal)
  }));
  const project = $derived(projects.data?.find((p) => p.id === projectId));
  const memberRows = $derived(
    members.data?.map((member) => ({ ...member, detail: ` · installation ${stateLabel(member.installation_role)}` }))
  );
  const directMembers = createQuery(() => ({
    queryKey: organizationKeys.projectMembers(selected, projectId),
    enabled: !!selected && !!projectId,
    queryFn: ({ signal }) => api.projectMembers(selected, projectId, signal)
  }));
  const directMemberRows = $derived(
    directMembers.data?.map(({ project_role: role, ...member }) => ({ ...member, role, detail: '' }))
  );
  const canCreate = $derived(access.allows('POST /api/v1/organizations'));
  const editable = $derived(
    access.allows('PATCH /api/v1/organizations/{organization_id}') &&
      (canCreate || !!members.data?.some((m) => m.user_id === access.user?.id && m.role === 'manager'))
  );
  $effect(() => {
    if (organizations.data && !organizations.data.some((o) => o.id === selected))
      selected = organizations.data[0]?.id ?? '';
  });
  $effect(() => {
    if (projects.data && !projects.data.some((p) => p.id === projectId)) projectId = projects.data[0]?.id ?? '';
  });
  $effect(() => {
    void selected;
    name = '';
    projectName = '';
  });
  $effect(() => {
    void selected;
    void projectId;
    renameProject = '';
  });
  async function removeMember(email: string, scope: string, action: () => Promise<unknown>) {
    if (
      !(await confirmAction({
        title: `Remove ${email}?`,
        body: `They lose access granted through this ${scope}.`,
        confirmLabel: 'Remove member',
        danger: true
      }))
    )
      return;
    await run(action);
  }
  function run<T>(send: () => Promise<T>, after?: (value: T) => void | Promise<void>) {
    return write.run(
      send,
      async (value) => {
        await after?.(value);
        notify('Saved.');
        await client.invalidateQueries({ queryKey: projectKeys.root }, { throwOnError: true });
      },
      {
        failure: (cause, stage) =>
          stage === 'accept' ? `Saved, but refreshing failed. ${errorMessage(cause)}` : errorMessage(cause)
      }
    );
  }
</script>

<PageTitle title="Organizations" />
<PageHeader
  title="Organizations"
  description="Group projects under shared management and budgets. Installation roles still determine which operations each person can perform."
/>
<FormErrorSummary message={write.error} />

{#if canCreate}
  <form
    class="filter-bar"
    onsubmit={(e) => {
      e.preventDefault();
      void run(
        () => intents.submit('create-organization', newName.trim(), (input, id) => api.createOrganization(input, id)),
        (o) => {
          newName = '';
          client.setQueryData<Organization[]>(organizationKeys.all, (current = []) => [
            ...current.filter((item) => item.id !== o.id),
            o
          ]);
          selected = o.id;
        }
      );
    }}
  >
    <InputField label="New organization name" required maxlength={100} bind:value={newName} disabled={write.busy} />
    <Button variant="primary" type="submit" disabled={write.busy}>Create organization</Button>
  </form>
{/if}
<QueryView
  query={organizations}
  loading="Loading organizations…"
  failure={errorMessage(organizations.error)}
  emptyWhen={!organization}
>
  {#snippet empty()}
    <EmptyState title="No organizations yet">Organizations group projects and people under one owner.</EmptyState>
  {/snippet}
  {#if organization}
    <div class="filter-bar">
      <SelectField
        label="Organization"
        bind:value={selected}
        options={[
          { value: '', label: 'Choose an organization', disabled: true },
          ...(organizations.data ?? []).map((o) => ({ value: o.id, label: o.name }))
        ]}
      />
    </div>
    {#if !editable && !members.isPending}<ReadOnlyNote>
        You have read-only access to this organization.
      </ReadOnlyNote>{/if}
    {#if editable}<form
        class="filter-bar"
        onsubmit={(e) => {
          e.preventDefault();
          void run(
            () => api.renameOrganization(selected, name.trim(), organization.etag),
            () => {
              name = '';
            }
          );
        }}
      >
        <InputField
          label="Rename organization"
          required
          maxlength={100}
          placeholder={organization.name}
          bind:value={name}
          disabled={write.busy}
        /><Button type="submit" disabled={write.busy}>Save name</Button>
      </form>{/if}
    {#key selected}
      <AggregateBudgetPanel organizationId={selected} {editable} />
      <section class="card stack-card" aria-labelledby="organization-members">
        <h2 id="organization-members">Organization members</h2>
        <p class="section-help">
          Managers inherit management of every contained project. Direct project memberships remain independent. Only
          people who already have an account can be added.
        </p>
        <MemberList
          {members}
          rows={memberRows}
          {editable}
          busy={write.busy}
          loadingLabel="Loading members…"
          emptyText="No organization members yet."
          removeLabel={(member) => `Remove ${member.email}`}
          submitLabel="Add to organization"
          onRemove={(member) => {
            const { id, etag } = organization;
            return removeMember(member.email, 'organization', () =>
              api.removeOrganizationMember(id, member.user_id, etag)
            );
          }}
          onAdd={(memberId, memberRole) =>
            run(() => api.putOrganizationMember(organization.id, memberId, memberRole, organization.etag))}
        />
      </section>
    {/key}
    <section class="card stack-card" aria-labelledby="organization-projects">
      <h2 id="organization-projects">Projects</h2>
      {#if projects.isError}<Callout tone="danger">
          {errorMessage(projects.error)}
        </Callout>{/if}
      {#if editable}<form
          class="filter-bar"
          onsubmit={(e) => {
            e.preventDefault();
            const target = selected;
            void run(
              () =>
                intents.submit(
                  'create-project',
                  { organization: target, name: projectName.trim() },
                  (input, requestId) => api.createOrganizationProject(input.organization, input.name, requestId)
                ),
              (p) => {
                projectName = '';
                client.setQueryData<Awaited<ReturnType<typeof api.organizationProjects>>>(
                  organizationKeys.projects(target),
                  (current = []) => [...current.filter((item) => item.id !== p.id), p]
                );
                if (selected === target) projectId = p.id;
              }
            );
          }}
        >
          <InputField
            label="New project name"
            required
            maxlength={100}
            bind:value={projectName}
            disabled={write.busy}
          /><Button type="submit" disabled={write.busy}>Create organization project</Button>
        </form>{/if}
      {#if projects.isPending}<Skeleton label="Loading projects…" rows={2} />
      {:else if project}<div class="filter-bar">
          <SelectField
            label="Organization project"
            bind:value={projectId}
            options={(projects.data ?? []).map((p) => ({ value: p.id, label: p.name }))}
          />
        </div>
        <p class="section-help">Use Project policies, API keys and Notifications to manage this project's controls.</p>
        {#if editable}<form
            class="filter-bar"
            onsubmit={(e) => {
              e.preventDefault();
              void run(
                () => api.renameProject(selected, projectId, renameProject.trim(), project.etag),
                () => {
                  renameProject = '';
                }
              );
            }}
          >
            <InputField
              label="Rename project"
              required
              maxlength={100}
              placeholder={project.name}
              bind:value={renameProject}
              disabled={write.busy}
            /><Button type="submit" disabled={write.busy}>Save project name</Button>
          </form>{/if}
        {#key project.id}
          <h3>Direct project members</h3>
          <p class="section-help">Organization memberships above apply in addition to this list.</p>
          <MemberList
            members={directMembers}
            rows={directMemberRows}
            {editable}
            busy={write.busy}
            loadingLabel="Loading project members…"
            emptyText="No direct project members yet."
            removeLabel={(member) => `Remove project member ${member.email}`}
            submitLabel="Add to project"
            onRemove={(member) => {
              const organizationId = organization.id;
              const { id, etag } = project;
              return removeMember(member.email, 'project', () =>
                api.removeProjectMember(organizationId, id, member.user_id, etag)
              );
            }}
            onAdd={(memberId, memberRole) =>
              run(() => api.putProjectMember(organization.id, project.id, memberId, memberRole, project.etag))}
          />
        {/key}
      {:else if !projects.isError}<p class="section-help">No projects in this organization.</p>{/if}
    </section>
  {/if}
</QueryView>

<style>
  .stack-card > .filter-bar {
    margin-top: 0;
  }
</style>
