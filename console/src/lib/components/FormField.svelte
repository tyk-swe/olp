<script lang="ts">
  import type { Snippet } from 'svelte';

  type ControlAttributes = {
    id: string;
    'aria-invalid': 'true' | undefined;
    'aria-describedby': string | undefined;
  };

  let {
    label,
    error,
    hint,
    full = false,
    control
  }: {
    label: string;
    error: string | undefined;
    hint?: string;
    full?: boolean;
    control: Snippet<[ControlAttributes]>;
  } = $props();

  const id = $props.id();
  const errorId = `${id}-error`;
  const hintId = `${id}-hint`;
</script>

<div class="form-field" class:full>
  <label for={id}>{label}</label>
  {@render control({
    id,
    'aria-invalid': error ? 'true' : undefined,
    'aria-describedby':
      [error && errorId, hint && hintId].filter(Boolean).join(' ') || undefined
  })}
  {#if hint}<small id={hintId}>{hint}</small>{/if}
  {#if error}<p class="field-error" id={errorId}>{error}</p>{/if}
</div>
