<script lang="ts" generics="Value extends string | number | null | undefined">
  import type { HTMLInputAttributes } from 'svelte/elements';
  import { localTimeZoneName } from '#lib/format.js';
  import InputField from './InputField.svelte';

  type Props = Omit<
    HTMLInputAttributes,
    | 'id'
    | 'type'
    | 'value'
    | 'aria-invalid'
    | 'aria-describedby'
    | 'bind:value'
    | 'bind:checked'
    | 'bind:group'
    | 'bind:files'
  > & {
    label: string;
    type?: 'datetime-local' | 'text';
    error?: string;
    externalErrorId?: string;
    hint?: string;
    full?: boolean;
    compact?: boolean;
    value: Value;
  };

  let {
    label,
    type = 'datetime-local',
    error,
    externalErrorId,
    hint,
    full = false,
    compact = false,
    value = $bindable(),
    ...input
  }: Props = $props();

  const timeZone = $derived.by(() => {
    if (typeof value === 'string' && value.trim()) {
      const parsed = new Date(value);
      if (!Number.isNaN(parsed.valueOf())) return localTimeZoneName(parsed);
    }
    return localTimeZoneName();
  });

  const fieldHint = $derived(
    type === 'datetime-local' ? (hint ? `Local time (${timeZone}). ${hint}` : `Local time (${timeZone}).`) : hint
  );
</script>

<InputField {label} {type} {error} {externalErrorId} hint={fieldHint} {full} {compact} bind:value {...input} />
