<script lang="ts">
  import FormActions from '#lib/components/FormActions.svelte';
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import QueryView from '#lib/components/QueryView.svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { resolve } from '$app/paths';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { projectKeys } from '#lib/domain/projects/projectKeys.js';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { listGroups, saveMapping, type Group } from './api';
  import { validateMapping, type MappingDraft, type Membership } from './mappingDraft';
  import { scimKeys } from './scimKeys';
  const roleLabels: Record<Exclude<MappingDraft['role'], ''>, string> = {
    viewer: 'Viewer',
    developer: 'Developer',
    operator: 'Operator',
    owner: 'Owner'
  };
  const scopeLabels: Record<MappingDraft['scope'], string> = { assigned: 'Assigned projects', global: 'All projects' };
  const projectRoleLabels: Record<Membership['role'], string> = { viewer: 'Viewer', manager: 'Manager' };
  const access = useRole();
  const client = useQueryClient();
  const groups = createQuery(() => ({ queryKey: scimKeys.groups(), queryFn: ({ signal }) => listGroups(signal) }));
  const projects = createQuery(projectQueries.all);
  const editable = $derived(access.allows('PUT /api/v1/scim/groups/{scim_id}/mapping'));
  let current = $state<Group | null>(null);
  let role = $state<MappingDraft['role']>('');
  let scope = $state<MappingDraft['scope']>('assigned');
  let memberships = $state<MappingDraft['memberships']>([]);
  const write = useAction<string>();
  function edit(group: Group) {
    current = group;
    role = group.mapping.role ?? '';
    scope = group.mapping.accessScope ?? 'assigned';
    memberships = (group.mapping.projects ?? []).map((p) => ({ ...p, id: crypto.randomUUID() }));
    write.reset();
  }
  async function submit(event: SubmitEvent) {
    event.preventDefault();
    const form = event.currentTarget as HTMLFormElement;
    const group = current;
    if (!group || !editable || write.busy) return;
    const checked = validateMapping({ role, scope, memberships });
    if (!write.check(checked)) return focusFormError(form);
    const saved = await write.run(
      () => saveMapping(group, checked.value),
      async (result) => {
        edit(result);
        notify('Group access saved.');
        await client.invalidateQueries({ queryKey: scimKeys.groups() });
        await client.invalidateQueries({ queryKey: projectKeys.root });
      },
      { fallback: 'Could not save the group mapping.' }
    );
    if (!saved) await focusFormError(form);
  }
</script>

<PageTitle title="SCIM provisioning" />
<section class="card stack-card" aria-labelledby="scim-setup">
  <h2 id="scim-setup">Connect a directory</h2>
  <p class="section-help">
    Use this installation’s public origin with <code>/scim/v2</code> as the base URL. Create an installation-wide
    management token with the
    <code>access</code>
    scope in
    <a href={resolve('identity/tokens')}>Management tokens</a>, and supply it as the Bearer credential in your
    directory.
  </p>
  <p class="section-help">
    Discovery is available at <code>/ServiceProviderConfig</code>,
    <code>/ResourceTypes</code>, and <code>/Schemas</code>. Users start with the viewer role and assigned project
    access. Passwords are managed separately, and SCIM does not create sign-in credentials.
  </p>
  <p class="section-help">
    Group grants below combine with base user grants. Removing a group removes its inherited access, while direct
    memberships remain. Disabling a user revokes their sessions. An owner’s local takeover prevents further SCIM edits
    to that identity.
  </p>
</section>
<QueryView
  query={groups}
  loading="Loading provisioned groups…"
  failure="Could not load SCIM groups."
  emptyWhen={!groups.data?.length}
>
  {#snippet empty()}
    <EmptyState title="No SCIM groups have been provisioned yet">
      Synchronize a group from your directory to configure its access here.
    </EmptyState>
  {/snippet}
  <section class="section" aria-labelledby="scim-groups">
    <h2 id="scim-groups">Provisioned groups</h2>
    <ul class="card groups">
      {#each groups.data as group (group.id)}<li>
          <div>
            <strong>{group.display_name}</strong>
            <p class="section-help">
              {group.member_count} managed members · {group.mapping.role
                ? roleLabels[group.mapping.role]
                : 'No additional role'} · {group.mapping.projects?.length ?? 0}
              {(group.mapping.projects?.length ?? 0) === 1 ? 'project' : 'projects'}
            </p>
          </div>
          <Button small type="submit" disabled={write.busy} onclick={() => edit(group)}>
            {editable ? 'Edit' : 'View'}
            {group.display_name}
          </Button>
        </li>{/each}
    </ul>
  </section>
</QueryView>
{#if current}<form class="card stack-card" onsubmit={submit} aria-label="SCIM group mapping">
    <h2>{current.display_name}</h2>
    <p class="section-help">
      Edits revoke affected managed-user sessions. A directory update preserves an omitted OLP extension, and explicitly
      supplied mappings replace these values.
    </p>
    <fieldset class="stack" disabled={!editable || write.busy}>
      <SelectField
        label="Additional installation role"
        bind:value={role}
        placeholder="No additional role"
        options={Object.entries(roleLabels).map(([value, label]) => ({ value, label }))}
      />
      <SelectField
        label="Access scope"
        bind:value={scope}
        hint="Installation operations still require their existing role. Global scope broadens access to all projects."
        options={scopeLabels}
      />
      <h3>Inherited project memberships</h3>
      {#each memberships as member (member.id)}<div class="membership">
          <SelectField
            label="Project"
            error={write.fieldErrors[member.id]}
            bind:value={member.value}
            placeholder="Choose a project"
            options={(projects.data ?? []).map((project) => ({ value: project.id, label: project.name }))}
          />
          <SelectField label="Project role" bind:value={member.role} options={projectRoleLabels} />
          <Button variant="quiet" small onclick={() => (memberships = memberships.filter((p) => p.id !== member.id))}>
            Remove membership
          </Button>
        </div>
      {/each}
      <Button
        disabled={memberships.length >= 100}
        onclick={() => (memberships = [...memberships, { id: crypto.randomUUID(), value: '', role: 'viewer' }])}
      >
        Add project membership
      </Button>
    </fieldset>
    <FormErrorSummary message={write.error} flush />
    <FormActions
      sticky
      submit={editable ? 'Save group access' : undefined}
      busyLabel="Saving…"
      busy={write.busy}
      onCancel={() => (current = null)}
      cancelLabel="Close"
    />
  </form>{/if}

<style>
  .groups {
    margin: 0;
    padding: 0;
    list-style: none;
  }

  .groups li {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space);
    padding: 0.75rem var(--pad-card);
  }

  .groups li + li {
    border-top: 1px solid var(--border-hairline);
  }

  .groups p {
    margin: 0;
  }

  fieldset > :global(.button) {
    justify-self: start;
  }

  .membership {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    align-items: start;
    gap: var(--space);
  }

  .membership > :global(button) {
    grid-column: 1 / -1;
    justify-self: start;
  }
</style>
