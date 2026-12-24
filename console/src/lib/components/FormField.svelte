<script lang="ts">
  import type { Snippet } from 'svelte';
  import FieldError from '#lib/components/FieldError.svelte';

  type ControlAttributes = { id: string; 'aria-invalid': 'true' | undefined; 'aria-describedby': string | undefined };

  let {
    label,
    error,
    externalErrorId,
    hint,
    full = false,
    compact = false,
    control
  }: {
    label: string;
    error?: string;
    externalErrorId?: string;
    hint?: string;
    full?: boolean;
    compact?: boolean;
    control: Snippet<[ControlAttributes]>;
  } = $props();

  const id = $props.id();
  const errorId = `${id}-error`;
  const hintId = `${id}-hint`;
</script>

<div class="form-field" class:full class:compact>
  <label for={id}>{label}</label>
  {@render control({
    id,
    'aria-invalid': error || externalErrorId ? 'true' : undefined,
    'aria-describedby': [error && errorId, externalErrorId, hint && hintId].filter(Boolean).join(' ') || undefined
  })}
  {#if hint}<small id={hintId}>{hint}</small>{/if}
  <FieldError id={errorId} message={error} />
</div>
