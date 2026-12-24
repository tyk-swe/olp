<script lang="ts" generics="Value extends string | number | null | undefined">
  import type { HTMLInputAttributes } from 'svelte/elements';
  import FormField from './FormField.svelte';

  type Props = Omit<
    HTMLInputAttributes,
    'id' | 'value' | 'aria-invalid' | 'aria-describedby' | 'bind:value' | 'bind:checked' | 'bind:group' | 'bind:files'
  > & {
    label: string;
    error?: string;
    externalErrorId?: string;
    hint?: string;
    full?: boolean;
    compact?: boolean;
    value: Value;
  };

  let {
    label,
    error,
    externalErrorId,
    hint,
    full = false,
    compact = false,
    value = $bindable(),
    ...input
  }: Props = $props();
</script>

<FormField {label} {error} {externalErrorId} {hint} {full} {compact}>
  {#snippet control(attributes)}
    <input {...attributes} {...input} bind:value />
  {/snippet}
</FormField>
