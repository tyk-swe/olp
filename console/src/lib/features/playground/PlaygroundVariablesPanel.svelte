<script lang="ts">
  import InputField from '#lib/components/InputField.svelte';
  import type { PromptLibraryState } from './promptLibraryState.svelte';

  let {
    promptLibrary,
    compact = false,
    disabled = false
  }: { promptLibrary: PromptLibraryState; compact?: boolean; disabled?: boolean } = $props();
</script>

{#if promptLibrary.hasVariables}
  <section class="variables-panel" class:compact aria-label="Prompt variables" data-testid="prompt-variables-panel">
    <div class="variables-head">
      <span class="variables-title">Variables ({promptLibrary.variables.length})</span>
      <small class="variables-hint">Substituted on run; {'{{name}}'} stays intact.</small>
    </div>

    <div class="variables-grid" class:compact>
      {#each promptLibrary.variables as variable (variable.name)}
        {@const missing = promptLibrary.missingVariables.includes(variable.name)}
        <InputField
          label={variable.name}
          required={variable.required}
          value={promptLibrary.variableValues[variable.name] ?? ''}
          placeholder={`Value for {{${variable.name}}}`}
          error={missing ? `Enter a value for ${variable.name}.` : undefined}
          {disabled}
          oninput={(event) => promptLibrary.setVariableValue(variable.name, event.currentTarget.value)}
        />
      {/each}
    </div>
  </section>
{/if}

<style>
  .variables-panel {
    display: grid;
    gap: 0.5rem;
    padding: 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
  }
  .variables-panel.compact {
    padding: 0.625rem;
  }
  .variables-head {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    justify-content: space-between;
    gap: 0.375rem;
  }
  .variables-title {
    font-size: var(--text-control-sm);
    font-weight: 600;
  }
  .variables-hint {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .variables-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 0.625rem;
    align-items: start;
  }
  .variables-grid.compact {
    grid-template-columns: minmax(0, 1fr);
  }
  .variables-grid :global(label) {
    font-family: var(--font-mono);
    font-size: var(--text-caption);
  }
  @media (max-width: 40rem) {
    .variables-grid {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
