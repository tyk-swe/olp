<script lang="ts" generics="Value extends string | number | null | undefined">
  import type { Snippet } from 'svelte';
  import type { HTMLSelectAttributes } from 'svelte/elements';
  import FormField from './FormField.svelte';

  type Props = Omit<
    HTMLSelectAttributes,
    'id' | 'value' | 'aria-invalid' | 'aria-describedby' | 'bind:value'
  > & {
    label: string;
    error: string | undefined;
    hint?: string;
    full?: boolean;
    value: Value;
    children: Snippet;
  };

  let {
    label,
    error,
    hint,
    full = false,
    value = $bindable(),
    children,
    ...input
  }: Props = $props();
</script>

<FormField {label} {error} {hint} {full}>
  {#snippet control(attributes)}
    <select {...attributes} {...input} bind:value>
      {@render children()}
    </select>
  {/snippet}
</FormField>
