<script lang="ts">
  import CommandSnippet from '#lib/components/CommandSnippet.svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { registryQuery } from './api.js';

  let open = $state(false);
  let search = $state('');
  let selected = $state('');
  const registry = createQuery(() => ({ ...registryQuery, enabled: open }));
  const term = $derived(search.trim().toLowerCase());
  const matches = $derived(registry.data?.filter((name) => name.toLowerCase().includes(term)) ?? []);
</script>

<Button class="self-start" aria-expanded={open} onclick={() => (open = !open)}>
  {open ? 'Hide community providers' : 'Browse community providers'}
</Button>
{#if open}
  <p class="section-help">
    The community registry is separate from the reviewed WebAssembly index. Choosing a package only prepares a command.
  </p>
  <QueryView
    query={registry}
    loading="Loading community providers…"
    failure="The community registry is unavailable. You can still stage a package manually or review a manifest."
    compact
    keepOnRefreshError
    emptyWhen={!registry.data?.length}
  >
    {#snippet empty()}
      <EmptyState title="No community providers available" />
    {/snippet}
    <InputField label="Search by package or provider" type="search" spellcheck={false} bind:value={search} />
    <div role="radiogroup" aria-label="Community packages" class="scroll-choices">
      {#each matches as name (name)}
        <label class="check-field">
          <input type="radio" name="community-provider" value={name} bind:group={selected} />
          <code>{name}</code>
        </label>
      {:else}
        <p role="status">No matching packages. Try another name.</p>
      {/each}
    </div>
    {#if matches.includes(selected)}
      <CommandSnippet value={`olp-runner stage --source community:${selected} --dir DIR`} />
    {/if}
  </QueryView>
{/if}
