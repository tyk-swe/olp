<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import FilterStatus from '#lib/components/FilterStatus.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { focusFormError } from '#lib/editing/focusError.js';
  import type { ProviderModel } from './models';

  let {
    items,
    busy,
    busyAction = '',
    canManage = true,
    selection,
    select,
    toggle,
    manualNames = $bindable(),
    error,
    hint,
    declare
  }: {
    items: ProviderModel[];
    busy: boolean;
    busyAction?: string;
    canManage?: boolean;
    selection?: ReadonlySet<string>;
    select?: (ids: string[], enabled: boolean) => void;
    toggle?: (id: string, enabled: boolean) => void;
    manualNames: string;
    error?: string;
    hint?: string;
    declare: () => Promise<void>;
  } = $props();
  let search = $state('');
  let togglingId = $state('');
  $effect(() => {
    if (!busy) togglingId = '';
  });
  const query = $derived(search.trim().toLowerCase());
  const visible = $derived(
    items.filter((item) =>
      [item.display_name, item.upstream_model].some((value) => value.toLowerCase().includes(query))
    )
  );
  const readOnly = $derived(!selection && !toggle);
  async function add(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    await declare();
    await focusFormError(form);
  }
</script>

<fieldset class="stack" disabled={busy}>
  {#if items.length}
    <div class="filter-bar">
      <InputField inline label="Search models" type="search" placeholder="Search models" bind:value={search} />
      {#if selection && select}
        <Button
          variant="quiet"
          onclick={() =>
            select?.(
              visible.map((item) => item.id),
              true
            )}
        >
          Select all
        </Button>
        <Button
          variant="quiet"
          onclick={() =>
            select?.(
              visible.map((item) => item.id),
              false
            )}
        >
          Clear
        </Button>
        <span class="muted">{selection.size} selected</span>
      {/if}
    </div>
    <FilterStatus count={visible.length} filtering={Boolean(query)} filterKey={query} itemLabel={['model', 'models']} />
    <!-- svelte-ignore a11y_no_noninteractive_tabindex (Keyboard focus enables scrolling the read-only model list.) -->
    <ul
      tabindex={readOnly ? 0 : undefined}
      role={readOnly ? 'region' : undefined}
      aria-label={readOnly ? 'Provider models' : undefined}
    >
      {#each visible as item (item.id)}
        <li>
          {#if selection}
            <label class="check-field">
              <input
                type="checkbox"
                checked={selection.has(item.id)}
                onchange={(event) => select?.([item.id], event.currentTarget.checked)}
              />
              {item.upstream_model}
            </label>
          {:else}
            <span>{item.upstream_model}</span>
          {/if}
          {#if item.display_name !== item.upstream_model}<small class="muted">{item.display_name}</small>{/if}
          {#if toggle}
            <Button
              small
              busy={busy && togglingId === item.id}
              disabled={!canManage || busy}
              srContext={item.upstream_model}
              onclick={() => {
                togglingId = item.id;
                toggle?.(item.id, !item.enabled);
              }}
            >
              {item.enabled ? 'Disable' : 'Enable'}
            </Button>
          {/if}
        </li>
      {:else}
        <li>No matching models</li>
      {/each}
    </ul>
  {:else if !hint}
    <p class="muted">No models yet</p>
  {/if}
  {#if hint}<p role="status">{hint}</p>{/if}
  {#if canManage}
    <Advanced label="Add models manually" open={Boolean(hint || error || !items.length)}>
      <form class="stack" onsubmit={add}>
        <TextareaField
          label="Upstream model identifiers"
          bind:value={manualNames}
          rows={3}
          hint="One model ID per line"
          {error}
        />
        <div>
          <Button
            type="submit"
            busy={busyAction ? busyAction === 'declare-models' : busy && !togglingId}
            disabled={busy}
          >
            Add models
          </Button>
        </div>
      </form>
    </Advanced>
  {/if}
</fieldset>

<style>
  ul {
    max-height: 45vh;
    overflow: auto;
  }
  ul:focus-visible {
    outline: 2px solid var(--focus);
    outline-offset: 2px;
  }
  li {
    display: flex;
    align-items: center;
    gap: var(--space);
    padding: 0.75rem 0;
    border-bottom: 1px solid var(--border-hairline);
    overflow-wrap: anywhere;
  }
  li :global(.button) {
    margin-left: auto;
  }
  .filter-bar :global(input[type='search']) {
    flex: 1 1 14rem;
  }
</style>
