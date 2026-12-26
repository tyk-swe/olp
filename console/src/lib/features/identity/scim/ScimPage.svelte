<script lang="ts">
  import FormActions from '#lib/components/FormActions.svelte';
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import QueryView from '#lib/components/QueryView.svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { resolve } from '$app/paths';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { projectKeys, projectQueries } from '#lib/domain/projects/api.js';
  import { validated, type Validation } from '#lib/editing/validation.js';
  import { listGroups, saveMapping, scimKeys, type Group, type Mapping } from './api';

  type Membership = { id: string; value: string; role: NonNullable<Mapping['projects']>[number]['role'] };
  type MappingDraft = {
    role: NonNullable<Mapping['role']> | '';
    scope: NonNullable<Mapping['accessScope']>;
    memberships: Membership[];
  };
  function projectError(member: Membership, index: number, all: Membership[]) {
    if (!member.value) return 'Choose a project.';
    return all.findIndex((other) => other.value === member.value) === index
      ? undefined
      : 'Choose each project at most once.';
  }
  function validateMapping({ role, scope, memberships }: MappingDraft): Validation<Mapping, string> {
    return validated<Mapping, string>(
      Object.fromEntries(memberships.map((member, index) => [member.id, projectError(member, index, memberships)])),
      () => ({
        ...(role ? { role } : {}),
        accessScope: scope,
        projects: memberships.map(({ value, role }) => ({ value, role }))
      })
    );
  }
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
  let mappingFormEl = $state<HTMLFormElement>();
  const write = useAction<string>();

  function removeMembership(id: string, index: number, origin?: Element | null) {
    memberships = memberships.filter((p) => p.id !== id);
    void focusAfterRemoval({
      index,
      origin,
      container: () => mappingFormEl,
      getItems: () => mappingFormEl?.querySelectorAll<HTMLButtonElement>('[data-remove-membership]'),
      fallback: '[data-add-membership]'
    });
  }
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

<section class="card stack-card" aria-labelledby="scim-setup">
  <h2 id="scim-setup">Connect a directory</h2>
  <p class="section-help">Base URL <code>/scim/v2</code> · Discovery <code>/ServiceProviderConfig</code></p>
  <p class="section-help">
    Use an installation-wide <a href={resolve('identity/tokens')}>management token</a> with the <code>access</code> scope.
  </p>
</section>
<QueryView
  query={groups}
  loading="Loading provisioned groups…"
  failure="Could not load SCIM groups."
  emptyWhen={!groups.data?.length}
>
  {#snippet empty()}
    <EmptyState title="No SCIM groups provisioned">
      Provisioned directory groups will appear here after your identity provider syncs via SCIM.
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
          <Button small type="submit" busy={false} disabled={write.busy} onclick={() => edit(group)}>
            {editable ? 'Edit' : 'View'}
            {group.display_name}
          </Button>
        </li>{/each}
    </ul>
  </section>
</QueryView>
{#if current}<form class="card stack-card" bind:this={mappingFormEl} onsubmit={submit} aria-label="SCIM group mapping">
    <h2>{current.display_name}</h2>
    <fieldset class="stack" disabled={!editable || write.busy}>
      <SelectField
        label="Additional installation role"
        bind:value={role}
        placeholder="No additional role"
        options={Object.entries(roleLabels).map(([value, label]) => ({ value, label }))}
      />
      <SelectField label="Access scope" bind:value={scope} options={scopeLabels} />
      <h3>Inherited project memberships</h3>
      {#each memberships as member, index (member.id)}<div class="membership">
          <SelectField
            label="Project"
            error={write.fieldErrors[member.id]}
            bind:value={member.value}
            placeholder="Choose a project"
            options={(projects.data ?? []).map((project) => ({ value: project.id, label: project.name }))}
          />
          <SelectField label="Project role" bind:value={member.role} options={projectRoleLabels} />
          <Button
            variant="quiet"
            small
            data-remove-membership
            srContext={`row ${index + 1}`}
            onclick={(event) => removeMembership(member.id, index, event.currentTarget)}
          >
            Remove membership
          </Button>
        </div>
      {/each}
      <Button
        data-add-membership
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
