<script lang="ts" generics="Value extends string | number | null | undefined">
  import type { HTMLTextareaAttributes } from 'svelte/elements';
  import FormField from './FormField.svelte';

  type Props = Omit<HTMLTextareaAttributes, 'value' | 'bind:value'> & {
    label: string;
    error?: string;
    externalErrorId?: string;
    hint?: string;
    full?: boolean;
    compact?: boolean;
    inline?: boolean;
    value: Value;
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
    ...input
  }: Props = $props();
</script>

{#if inline}
  <textarea {...input} aria-label={input['aria-label'] ?? label} bind:value></textarea>
{:else}
  <FormField
    {compact}
    id={input.id ?? undefined}
    {label}
    {error}
    {externalErrorId}
    {hint}
    {full}
    required={Boolean(input.required)}
  >
    {#snippet control(attributes)}
      <textarea {...attributes} {...input} bind:value></textarea>
    {/snippet}
  </FormField>
{/if}
