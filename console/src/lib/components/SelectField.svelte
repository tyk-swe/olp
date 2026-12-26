<script lang="ts" generics="Value extends string | number | null | undefined">
  import type { Snippet } from 'svelte';
  import type { HTMLSelectAttributes } from 'svelte/elements';
  import FormField from './FormField.svelte';

  type Option = { value: Value; label: string; disabled?: boolean };
  type OptionGroup = { label: string; disabled?: boolean; options: readonly Option[] };
  type Props = Omit<HTMLSelectAttributes, 'value' | 'bind:value'> & {
    label: string;
    error?: string;
    externalErrorId?: string;
    hint?: string;
    full?: boolean;
    compact?: boolean;
    inline?: boolean;
    value: Value;
    placeholder?: string;
    options?: readonly Option[] | Readonly<Record<Extract<Value, string>, string>>;
    groups?: readonly OptionGroup[];
    children?: Snippet;
  };

  let {
    label,
    error,
    externalErrorId,
    hint,
    full = false,
    compact = false,
    inline = false,
    value = $bindable(),
    placeholder,
    options = [],
    groups = [],
    children,
    ...input
  }: Props = $props();

  const choices = $derived(
    Array.isArray(options)
      ? (options as readonly Option[])
      : Object.entries(options).map(([value, label]) => ({ value, label, disabled: false }) as Option)
  );
</script>

{#snippet selectControl(attributes?: Record<string, unknown>)}
  <select
    {...attributes}
    {...input}
    aria-label={inline ? (input['aria-label'] ?? label) : input['aria-label']}
    bind:value
  >
    {#if placeholder !== undefined}<option value="">{placeholder}</option>{/if}
    {#each choices as choice (choice.value)}
      <option value={choice.value} disabled={choice.disabled}>{choice.label}</option>
    {/each}
    {#each groups as group (group.label)}
      <optgroup label={group.label} disabled={group.disabled}>
        {#each group.options as choice (choice.value)}
          <option value={choice.value} disabled={choice.disabled}>{choice.label}</option>
        {/each}
      </optgroup>
    {/each}
    {@render children?.()}
  </select>
{/snippet}

{#if inline}
  {@render selectControl()}
{:else}
  <FormField
    {compact}
    id={input.id ?? undefined}
    {label}
    {externalErrorId}
    {error}
    {hint}
    {full}
    required={Boolean(input.required)}
  >
    {#snippet control(attributes)}
      {@render selectControl(attributes)}
    {/snippet}
  </FormField>
{/if}
