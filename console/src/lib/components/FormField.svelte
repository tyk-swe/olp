<script lang="ts">
  import type { Snippet } from 'svelte';
  import FieldError from '#lib/components/FieldError.svelte';

  type ControlAttributes = {
    id: string;
    required: boolean | undefined;
    'aria-invalid': 'true' | undefined;
    'aria-describedby': string | undefined;
  };

  let {
    id: explicitId,
    label,
    error,
    externalErrorId,
    describedBy,
    hint,
    unit,
    unitLabel,
    required = false,
    hasControl = true,
    full = false,
    compact = false,
    inline = false,
    control,
    children
  }: {
    id?: string;
    label: string;
    error?: string;
    externalErrorId?: string;
    describedBy?: string;
    hint?: string;
    unit?: string;
    unitLabel?: string;
    required?: boolean;
    hasControl?: boolean;
    full?: boolean;
    compact?: boolean;
    inline?: boolean;
    control?: Snippet<[ControlAttributes]>;
    children?: Snippet;
  } = $props();

  const generatedId = $props.id();
  const id = $derived(explicitId ?? generatedId);
  const errorId = $derived(`${id}-error`);
  const hintId = $derived(`${id}-hint`);
  const unitId = $derived(`${id}-unit`);
  const controlAttributes = $derived<ControlAttributes>({
    id,
    required: required || undefined,
    'aria-invalid': error || externalErrorId ? 'true' : undefined,
    'aria-describedby':
      [
        !inline && error && errorId,
        externalErrorId,
        describedBy,
        !inline && hint && hintId,
        unit && hasControl && unitId
      ]
        .filter(Boolean)
        .join(' ') || undefined
  });
</script>

{#snippet controlContent()}
  {#if unit && hasControl}
    <div class="form-field-control has-unit">
      {@render control?.(controlAttributes)}
      {#if unitLabel}
        <span class="form-field-unit">{unit}</span>
        <span id={unitId} class="sr-only">{unitLabel}</span>
      {:else}
        <span id={unitId} class="form-field-unit">{unit}</span>
      {/if}
    </div>
  {:else}
    {@render control?.(controlAttributes)}
    {@render children?.()}
  {/if}
{/snippet}

{#if inline}
  {@render controlContent()}
{:else}
  <div class="form-field" class:full class:compact>
    {#if hasControl}
      <label for={id}>
        {label}{#if required}<span class="required-marker" aria-hidden="true"></span>{/if}
      </label>
    {:else}
      <span class="field-label">{label}</span>
    {/if}
    {@render controlContent()}
    {#if hint}<small id={hintId}>{hint}</small>{/if}
    <FieldError id={errorId} message={error} />
  </div>
{/if}
