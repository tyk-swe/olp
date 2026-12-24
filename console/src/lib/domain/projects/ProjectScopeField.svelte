<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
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

  $effect(() => {
    if (!offerUnassigned && writable.length && !writable.some((membership) => membership.id === value)) {
      value = writable[0].id;
    }
  });
</script>

<div class="form-field project-scope">
  <label for={id}>Project</label>
  {#if memberships.isPending}<Skeleton inline label="Loading projects…" />{:else if memberships.isLoadingError}<span
      class="field-error"
      role="alert"
    >
      Projects are unavailable.
      <button class="text-button" type="button" onclick={() => memberships.refetch()}> Retry </button>
    </span>{:else}<select {id} bind:value {disabled} required={!offerUnassigned} aria-label="Project">
      {#if offerUnassigned}<option value="">
          Installation-wide
        </option>{/if}{#each writable as membership (membership.id)}<option value={membership.id}>
          {membership.name}
        </option>{/each}
    </select>{#if !offerUnassigned && !writable.length}<small>
        {#if globalScope}No project exists yet, and installation-wide resources of this kind need an operator or owner.{:else}Your
          project memberships are read-only. A project manager membership is required to create resources.{/if}
      </small>{/if}{/if}
</div>
