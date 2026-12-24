<script lang="ts" generics="Value extends string | number | null | undefined">
  import type { Snippet } from 'svelte';
  import type { HTMLSelectAttributes } from 'svelte/elements';
  import FormField from './FormField.svelte';

  type Option = { value: Value; label: string; disabled?: boolean };
  type Props = Omit<HTMLSelectAttributes, 'id' | 'value' | 'aria-invalid' | 'aria-describedby' | 'bind:value'> & {
    label: string;
    error?: string;
    externalErrorId?: string;
    hint?: string;
    full?: boolean;
    compact?: boolean;
    value: Value;
    placeholder?: string;
    options?: readonly Option[] | Readonly<Record<Extract<Value, string>, string>>;
    children?: Snippet;
  };

  let {
    label,
    error,
    externalErrorId,
    hint,
    full = false,
    compact = false,
    value = $bindable(),
    placeholder,
    options = [],
    children,
    ...input
  }: Props = $props();

  const choices = $derived(
    Array.isArray(options)
      ? (options as readonly Option[])
      : Object.entries(options).map(([value, label]) => ({ value, label, disabled: false }) as Option)
  );
</script>

<FormField {label} {error} {externalErrorId} {hint} {full} {compact}>
  {#snippet control(attributes)}
    <select {...attributes} {...input} bind:value>
      {#if placeholder !== undefined}<option value="">{placeholder}</option>{/if}
      {#each choices as choice (choice.value)}
        <option value={choice.value} disabled={choice.disabled}>{choice.label}</option>
      {/each}
      {@render children?.()}
    </select>
  {/snippet}
</FormField>
