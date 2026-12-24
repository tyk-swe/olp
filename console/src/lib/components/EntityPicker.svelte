<script lang="ts">
  import type { EntitySource } from './entityOptions.js';
  import InlineQueryError from './InlineQueryError.svelte';

  let {
    id,
    source,
    value = $bindable(''),
    emptyLabel,
    disabled = false,
    required = false,
    onchange,
    'aria-invalid': invalid,
    'aria-describedby': describedBy
  }: {
    id: string;
    source: EntitySource;
    value?: string;
    emptyLabel: string;
    disabled?: boolean;
    required?: boolean;
    onchange?: (value: string) => void;
    'aria-invalid'?: 'true';
    'aria-describedby'?: string;
  } = $props();

  // svelte-ignore state_referenced_locally (an entity picker never changes source after mount)
  const options = source();
  const known = $derived(options.data?.some((option) => option.value === value) ?? false);
</script>

{#if options.isError || (!options.isEnabled && !options.data)}
  <input
    {id}
    class="mono"
    bind:value
    {disabled}
    {required}
    aria-invalid={invalid}
    aria-describedby={describedBy}
    placeholder="Paste an ID"
    autocomplete="off"
    spellcheck="false"
    onchange={(event) => onchange?.(event.currentTarget.value)}
  />
  {#if options.isError}
    <InlineQueryError query={options} />
  {/if}
{:else}
  <select
    {id}
    bind:value
    disabled={disabled || options.isPending}
    {required}
    aria-invalid={invalid}
    aria-describedby={describedBy}
    aria-busy={options.isPending}
    onchange={(event) => onchange?.(event.currentTarget.value)}
  >
    <option value="">{options.isPending ? 'Loading…' : emptyLabel}</option>
    {#if value && !known}<option {value}>{value}</option>{/if}
    {#each options.data ?? [] as option (option.value)}
      <option value={option.value}>
        {option.detail ? `${option.label} · ${option.detail}` : option.label}
      </option>
    {/each}
  </select>
{/if}
