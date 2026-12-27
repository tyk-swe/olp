<script lang="ts">
  import QueryError from '#lib/components/QueryError.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import Button from '#lib/components/Button.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { hasChanges } from '#lib/editing/unsavedChanges.js';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import type { ManagementTokenScope } from '#lib/features/identity/tokens/api.js';
  import type { Project } from '#lib/domain/projects/api.js';
  import { newTokenDraft, type TokenDraft, type TokenField } from './tokenDraft';

  let {
    submitting,
    error,
    errors,
    projects,
    onSubmit,
    onDirtyChange
  }: {
    submitting: boolean;
    error: string;
    errors: FieldErrors<TokenField>;
    projects: {
      isPending: boolean;
      isError: boolean;
      error: unknown;
      data?: Project[];
      refetch: () => Promise<unknown>;
    };
    onSubmit: (draft: TokenDraft) => Promise<boolean>;
    onDirtyChange?: (dirty: boolean) => void;
  } = $props();

  const expiryChoices = [
    { value: 7, label: '7 days' },
    { value: 30, label: '30 days' },
    { value: 90, label: '90 days' },
    { value: 180, label: '180 days' },
    // The server caps expiry at 366 days on its own clock; 365 leaves a
    // day of headroom for client clock skew.
    { value: 365, label: '365 days' }
  ];
  const scopeLabels: Record<ManagementTokenScope, string> = {
    read: 'Read management state',
    access_read: 'Read members and sessions',
    access: 'Manage members and provisioning',
    settings: 'Manage settings and pricing',
    configure: 'Manage providers and routes',
    keys: 'Manage API keys',
    manage_organization: 'Manage organizations',
    manage_projects: 'Manage installation projects',
    playground: 'Use the playground',
    read_payloads: 'Read captured request payloads',
    usage: 'Read usage and request history'
  };
  const scopes = Object.keys(scopeLabels) as ManagementTokenScope[];

  const id = $props.id();
  const initial = newTokenDraft();
  let draft = $state(newTokenDraft());
  const dirty = $derived(hasChanges(initial, $state.snapshot(draft)));
  $effect(() => onDirtyChange?.(dirty));

  function reported(field: 'scopes' | 'projectIds') {
    return errors[field] ? { 'aria-invalid': 'true' as const, 'aria-describedby': `${id}-${field}` } : {};
  }

  function toggle(scope: ManagementTokenScope) {
    draft.scopes = draft.scopes.includes(scope)
      ? draft.scopes.filter((item) => item !== scope)
      : [...draft.scopes, scope];
  }

  function toggleProject(projectId: string) {
    draft.projectIds = draft.projectIds.includes(projectId)
      ? draft.projectIds.filter((item) => item !== projectId)
      : [...draft.projectIds, projectId];
  }

  async function create(event: SubmitEvent) {
    event.preventDefault();
    const form = event.currentTarget as HTMLFormElement;
    if (await onSubmit(draft)) draft = newTokenDraft();
    else await focusFormError(form);
  }
</script>

{#snippet problemAt(field: 'scopes' | 'projectIds')}
  <FieldError id={`${id}-${field}`} message={errors[field]} />
{/snippet}

<form class="token-form stack" onsubmit={create} novalidate>
  <InputField
    label="Name"
    error={errors.name}
    type="text"
    autocomplete="off"
    bind:value={draft.name}
    placeholder="deploy-automation"
    maxlength={100}
  />
  <fieldset>
    <legend>Scopes</legend>
    {#each scopes as scope (scope)}
      <CheckField checked={draft.scopes.includes(scope)} onchange={() => toggle(scope)} {...reported('scopes')}>
        {scopeLabels[scope]}<code>{scope}</code>
      </CheckField>
    {/each}
    {@render problemAt('scopes')}
  </fieldset>
  <fieldset>
    <legend>Projects</legend>
    <label class="check-field">
      <input
        type="radio"
        name="token-projects"
        checked={draft.allProjects}
        onchange={() => (draft.allProjects = true)}
      />All projects
    </label>
    <label class="check-field">
      <input
        type="radio"
        name="token-projects"
        checked={!draft.allProjects}
        onchange={() => (draft.allProjects = false)}
        {...reported('projectIds')}
      />Selected projects
    </label>
    {#if !draft.allProjects}
      {#if projects.isPending}
        <Skeleton label="Loading projects…" rows={2} />
      {:else if projects.isError}
        <QueryError query={projects} message="Projects are unavailable." />
      {:else}{#each projects.data ?? [] as project (project.id)}<CheckField
            checked={draft.projectIds.includes(project.id)}
            onchange={() => toggleProject(project.id)}
            label={project.name}
          />{:else}<span> No projects yet. Create one under Access, Projects. </span>{/each}{/if}
    {/if}
    {@render problemAt('projectIds')}
  </fieldset>
  <SelectField
    label="Expires in"
    error={errors.expiresInDays}
    bind:value={draft.expiresInDays}
    options={expiryChoices}
  />
  <FormErrorSummary message={error} />
  <Button variant="primary" busy={submitting} type="submit">
    {submitting ? 'Creating…' : 'Create token'}
  </Button>
</form>

<style>
  .token-form > :global(.button) {
    justify-self: start;
  }

  fieldset {
    display: grid;
    gap: var(--space-tight);
  }

  legend {
    margin-bottom: var(--space-tight);
    font-weight: 600;
  }

  code {
    margin-left: auto;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
</style>
