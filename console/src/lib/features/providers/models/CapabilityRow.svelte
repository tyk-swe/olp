<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { stateTitle } from '#lib/format.js';
  import type { CapabilityDeclaration } from './models.js';

  let {
    capability,
    position,
    options,
    disabled,
    onUpdate,
    onRemove
  }: {
    capability: CapabilityDeclaration;
    position: number;
    options: CapabilityDeclaration[];
    disabled: boolean;
    onUpdate: (field: keyof CapabilityDeclaration, value: string) => void;
    onRemove: () => void;
  } = $props();

  const surfaceNames: Readonly<Record<string, string>> = { openai: 'OpenAI', anthropic: 'Anthropic', gemini: 'Gemini' };
  const operations = $derived([...new Set(options.map((option) => option.operation))]);
  const sameOperation = $derived(options.filter((option) => option.operation === capability.operation));
  const surfaces = $derived([...new Set(sameOperation.map((option) => option.surface))]);
  const modes = $derived(
    sameOperation.filter((option) => option.surface === capability.surface).map((option) => option.mode)
  );
  const fixed = $derived(disabled || !options.length);
</script>

{#snippet choice(
  label: string,
  value: string,
  choices: string[],
  field: keyof CapabilityDeclaration,
  format: (value: string) => string
)}
  <label>
    <span class="sr-only">{label} {position}</span><select
      {value}
      onchange={(event) => onUpdate(field, event.currentTarget.value)}
      disabled={fixed}
    >
      {#each choices as choice (choice)}<option value={choice}>{format(choice)}</option>{/each}
    </select>
  </label>
{/snippet}

<div class="capability-row">
  {@render choice('Operation', capability.operation, operations, 'operation', stateTitle)}
  {@render choice(
    'Client surface',
    capability.surface,
    surfaces,
    'surface',
    (surface) => surfaceNames[surface] ?? stateTitle(surface)
  )}
  {@render choice('Mode', capability.mode, modes, 'mode', stateTitle)}
  <Button
    variant="quiet"
    icon
    class="remove"
    aria-label={`Remove capability ${position}`}
    onclick={onRemove}
    {disabled}
  >
    <NavIcon name="close" size={16} />
  </Button>
</div>

<style>
  .capability-row {
    display: grid;
    grid-template-columns:
      minmax(8rem, 1.4fr) minmax(7rem, 1fr) minmax(6rem, 0.8fr)
      auto;
    align-items: center;
    gap: 0.5rem;
  }

  select {
    width: 100%;
  }

  @media (max-width: 64rem) {
    .capability-row {
      grid-template-columns: 1fr 1fr;
    }

    .capability-row :global(.remove) {
      justify-self: end;
    }
  }

  @media (max-width: 40rem) {
    .capability-row {
      grid-template-columns: 1fr auto;
    }

    label {
      grid-column: 1 / -1;
    }
  }
</style>
