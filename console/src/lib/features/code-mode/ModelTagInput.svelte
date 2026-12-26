<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import { focusAfterRemoval, restoreFocusAfterUnmount } from '#lib/a11y/focusHandoff.js';
  import { isValidModelIdentifier, parseModelTokens } from './drafts';

  let {
    label = 'Models',
    models = $bindable<string[]>(),
    suggestions = [],
    suggestionLabel = 'Available from pool',
    hint,
    error,
    disabled = false,
    placeholder = 'Type a model ID and press Enter',
    onchange
  }: {
    label?: string;
    models: string[];
    suggestions?: readonly string[];
    suggestionLabel?: string;
    hint?: string;
    error?: string;
    disabled?: boolean;
    placeholder?: string;
    onchange?: () => void;
  } = $props();

  let draft = $state('');
  let inputError = $state('');
  let containerEl = $state<HTMLDivElement>();
  let chipsEl = $state<HTMLDivElement>();
  let inputEl: HTMLInputElement | undefined;

  const unselectedSuggestions = $derived(suggestions.filter((item) => !models.includes(item)));

  function addMany(raw: string) {
    const tokens = parseModelTokens(raw);
    if (!tokens.length) {
      draft = '';
      inputError = '';
      return;
    }
    const invalid = tokens.find((token) => !isValidModelIdentifier(token));
    if (invalid) {
      inputError = `“${invalid}” is not a valid model identifier.`;
      return;
    }
    const added = tokens.filter((token) => !models.includes(token));
    if (added.length) {
      models = [...models, ...added];
      onchange?.();
    }
    draft = '';
    inputError = '';
  }

  function remove(model: string, restoreFocus = false, origin?: Element | null) {
    const index = models.indexOf(model);
    if (index === -1) return;
    models = models.filter((item) => item !== model);
    onchange?.();
    if (!restoreFocus) return;
    void focusAfterRemoval({
      index,
      origin,
      container: () => containerEl,
      getItems: () => chipsEl?.querySelectorAll<HTMLButtonElement>('.chip-remove'),
      fallback: () => inputEl
    });
  }

  function addSuggestion(model: string, index: number, origin?: Element | null) {
    if (models.includes(model)) return;
    models = [...models, model];
    onchange?.();
    void focusAfterRemoval({
      index,
      origin,
      container: () => containerEl,
      getItems: () => containerEl?.querySelectorAll<HTMLButtonElement>('.suggestion'),
      fallback: () => inputEl
    });
  }

  function selectAllSuggestions(origin?: Element | null) {
    if (!unselectedSuggestions.length) return;
    models = [...models, ...unselectedSuggestions];
    onchange?.();
    void restoreFocusAfterUnmount(() => inputEl, { origin, container: () => containerEl });
  }

  function handleKeydown(event: KeyboardEvent) {
    if (event.key === 'Enter' || event.key === ',') {
      event.preventDefault();
      addMany(draft);
    } else if (event.key === 'Backspace' && !draft && models.length) {
      remove(models[models.length - 1]);
    }
  }

  function handlePaste(event: ClipboardEvent) {
    const pasted = event.clipboardData?.getData('text') ?? '';
    if (/[\s,]/.test(pasted)) {
      event.preventDefault();
      addMany(`${draft} ${pasted}`);
    }
  }
</script>

<FormField {label} error={inputError || error} {hint} full>
  {#snippet control(attributes)}
    <div class="tag-input" class:disabled bind:this={containerEl}>
      {#if models.length}
        <div class="chips" role="list" aria-label={label} bind:this={chipsEl}>
          {#each models as model (model)}
            <span class="chip" role="listitem">
              <code>{model}</code>
              <button
                type="button"
                class="chip-remove target-hit-area"
                aria-label={`Remove ${model}`}
                {disabled}
                onclick={(event) => remove(model, true, event.currentTarget)}
              >
                ×
              </button>
            </span>
          {/each}
        </div>
      {/if}
      <div class="entry">
        <input
          {...attributes}
          bind:this={inputEl}
          type="text"
          bind:value={draft}
          {placeholder}
          {disabled}
          onkeydown={handleKeydown}
          onpaste={handlePaste}
          onblur={() => {
            if (draft.trim()) addMany(draft);
          }}
        />
        <Button small disabled={disabled || !draft.trim()} onclick={() => addMany(draft)}>Add</Button>
      </div>
      {#if unselectedSuggestions.length}
        <div class="suggestions">
          <div class="suggestions-head">
            <span class="suggestions-label">{suggestionLabel}</span>
            {#if unselectedSuggestions.length > 1}
              <Button variant="quiet" small {disabled} onclick={(event) => selectAllSuggestions(event.currentTarget)}>
                Select all ({unselectedSuggestions.length})
              </Button>
            {/if}
          </div>
          <div class="suggestion-pills">
            {#each unselectedSuggestions as item, index (item)}
              <button
                type="button"
                class="suggestion"
                {disabled}
                onclick={(event) => addSuggestion(item, index, event.currentTarget)}
              >
                + <code>{item}</code>
              </button>
            {/each}
          </div>
        </div>
      {/if}
    </div>
  {/snippet}
</FormField>

<style>
  .tag-input {
    display: grid;
    gap: 0.5rem;
  }

  .chips {
    display: flex;
    flex-wrap: wrap;
    gap: 0.375rem;
  }

  .chip {
    display: inline-flex;
    align-items: center;
    gap: 0.375rem;
    padding: 0.2rem 0.45rem 0.2rem 0.625rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-pill);
    background: var(--surface-hover);
    font-size: var(--text-control-sm);
  }

  .chip-remove {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 1.25rem;
    height: 1.25rem;
    border-radius: var(--radius-pill);
    color: var(--foreground-muted);
    font-size: 1rem;
    line-height: 1;
  }

  .chip-remove:hover:not(:disabled) {
    background: var(--border-hairline);
    color: var(--foreground);
  }

  .entry {
    display: flex;
    gap: 0.5rem;
    align-items: center;
  }

  .entry input {
    flex: 1 1 auto;
    min-width: 0;
  }

  .suggestions {
    display: grid;
    gap: 0.375rem;
    padding: 0.625rem 0.75rem;
    border: 1px dashed var(--border);
    border-radius: var(--radius-field);
  }

  .suggestions-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    font-size: var(--text-caption);
    color: var(--foreground-muted);
  }

  .suggestion-pills {
    display: flex;
    flex-wrap: wrap;
    gap: 0.375rem;
  }

  .suggestion {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    padding: 0.2rem 0.625rem;
    border: 1px solid var(--border-field);
    border-radius: var(--radius-pill);
    background: var(--surface);
    color: var(--foreground);
    font-size: var(--text-control-sm);
  }

  .suggestion:hover:not(:disabled) {
    background: var(--surface-hover);
  }
</style>
