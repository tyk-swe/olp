<script lang="ts" generics="Value extends string | number | null | undefined">
  import type { HTMLInputAttributes } from 'svelte/elements';
  import FormField from './FormField.svelte';

  type Props = Omit<
    HTMLInputAttributes,
    'id' | 'value' | 'aria-invalid' | 'bind:value' | 'bind:checked' | 'bind:group' | 'bind:files'
  > & {
    id?: string;
    label: string;
    error?: string;
    externalErrorId?: string;
    hint?: string;
    unit?: string;
    unitLabel?: string;
    full?: boolean;
    compact?: boolean;
    inline?: boolean;
    value: Value;
    inputEl?: HTMLInputElement;
  };

  let {
    id,
    label,
    error,
    externalErrorId,
    'aria-describedby': describedBy,
    hint,
    unit,
    unitLabel,
    full = false,
    compact = false,
    inline = false,
    value = $bindable(),
    inputEl = $bindable(),
    ...input
  }: Props = $props();
</script>

<FormField
  {id}
  {label}
  {error}
  {externalErrorId}
  describedBy={describedBy ?? undefined}
  {hint}
  {unit}
  {unitLabel}
  {full}
  {compact}
  {inline}
  required={Boolean(input.required)}
>
  {#snippet control(attributes)}
    <input
      {...attributes}
      {...input}
      bind:this={inputEl}
      aria-label={inline ? (input['aria-label'] ?? label) : input['aria-label']}
      bind:value
    />
  {/snippet}
</FormField>
