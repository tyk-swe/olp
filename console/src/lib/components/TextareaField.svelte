<script lang="ts" generics="Value extends string | number | null | undefined">
  import type { HTMLTextareaAttributes } from 'svelte/elements';
  import FormField from './FormField.svelte';

  type Props = Omit<HTMLTextareaAttributes, 'id' | 'value' | 'aria-invalid' | 'aria-describedby' | 'bind:value'> & {
    label: string;
    error?: string;
    hint?: string;
    full?: boolean;
    compact?: boolean;
    value: Value;
  };

  let { label, error, hint, full = false, compact = false, value = $bindable(), ...input }: Props = $props();
</script>

<FormField {label} {error} {hint} {full} {compact}>
  {#snippet control(attributes)}
    <textarea {...attributes} {...input} bind:value></textarea>
  {/snippet}
</FormField>
