<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { projectQueries } from './api.js';

  let {
    value = $bindable(''),
    id = 'project-scope',
    disabled = false,
    unassigned
  }: { value: string; id?: string; disabled?: boolean; unassigned?: boolean } = $props();

  const access = useRole();
  const globalScope = $derived(access.user?.access_scope !== 'assigned');
  const offerUnassigned = $derived(unassigned ?? globalScope);
  const memberships = createQuery(projectQueries.memberships);
  const writable = $derived(
    (memberships.data ?? []).filter((membership) => globalScope || membership.role === 'manager')
  );
  const projectOptions = $derived(writable.map((membership) => ({ value: membership.id, label: membership.name })));
  const emptyWritableHint = $derived(
    !offerUnassigned && !writable.length
      ? globalScope
        ? 'No project exists yet, and installation-wide resources of this kind need an operator or owner.'
        : 'Your project memberships are read-only. A project manager membership is required to create resources.'
      : undefined
  );

  $effect(() => {
    if (!offerUnassigned && writable.length && !writable.some((membership) => membership.id === value)) {
      value = writable[0].id;
    }
  });
</script>

{#if memberships.isPending || memberships.isLoadingError}
  <FormField {id} label="Project" hasControl={false}>
    {#snippet control()}
      {#if memberships.isPending}
        <Skeleton inline label="Loading projects…" />
      {:else}
        <div class="project-scope-error">
          <FieldError id={`${id}-error`} message="Projects are unavailable." />
          <Button variant="quiet" small onclick={() => memberships.refetch()}>Retry</Button>
        </div>
      {/if}
    {/snippet}
  </FormField>
{:else}
  <SelectField
    {id}
    label="Project"
    aria-label="Project"
    bind:value
    {disabled}
    required={!offerUnassigned}
    placeholder={offerUnassigned ? 'Installation-wide' : undefined}
    options={projectOptions}
    hint={emptyWritableHint}
  />
{/if}

<style>
  .project-scope-error {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.375rem;
  }
</style>
