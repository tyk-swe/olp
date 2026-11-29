<script lang="ts">
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { stateTitle } from '#lib/format.js';
  import type { CapabilityDeclaration } from './models';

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

  const surfaceNames: Readonly<Record<string, string>> = {
    openai: 'OpenAI',
    anthropic: 'Anthropic',
    gemini: 'Gemini'
  };
  const operations = $derived([
    ...new Set(options.map((option) => option.operation))
  ]);
  const sameOperation = $derived(
    options.filter((option) => option.operation === capability.operation)
  );
  const surfaces = $derived([
    ...new Set(sameOperation.map((option) => option.surface))
  ]);
  const modes = $derived(
    sameOperation
      .filter((option) => option.surface === capability.surface)
      .map((option) => option.mode)
  );
  const fixed = $derived(disabled || !options.length);
</script>

<div class="capability-row">
  <label>
    <span class="sr-only">Operation {position}</span><select
      value={capability.operation}
      onchange={(event) => onUpdate('operation', event.currentTarget.value)}
      disabled={fixed}
    >
      {#each operations as operation (operation)}<option value={operation}>
          {stateTitle(operation)}
        </option>{/each}
    </select>
  </label>
  <label>
    <span class="sr-only">Client surface {position}</span><select
      value={capability.surface}
      onchange={(event) => onUpdate('surface', event.currentTarget.value)}
      disabled={fixed}
    >
      {#each surfaces as surface (surface)}<option value={surface}>
          {surfaceNames[surface] ?? stateTitle(surface)}
        </option>{/each}
    </select>
  </label>
  <label>
    <span class="sr-only">Mode {position}</span><select
      value={capability.mode}
      onchange={(event) => onUpdate('mode', event.currentTarget.value)}
      disabled={fixed}
    >
      {#each modes as mode (mode)}<option value={mode}>
          {stateTitle(mode)}
        </option>{/each}
    </select>
  </label>
  <button
    class="button button-quiet button-icon remove"
    type="button"
    aria-label={`Remove capability ${position}`}
    onclick={onRemove}
    {disabled}
  >
    <NavIcon name="close" size={16} />
  </button>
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

    .remove {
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
