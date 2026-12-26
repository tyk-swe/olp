<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { errorMessage } from '#lib/management/http.js';
  import type { PromptLibraryState } from './promptLibraryState.svelte';

  let {
    promptLibrary,
    compact = false,
    disabled = false
  }: { promptLibrary: PromptLibraryState; compact?: boolean; disabled?: boolean } = $props();

  const id = $props.id();

  const promptOptions = $derived([
    { value: '', label: 'Select a saved prompt…' },
    ...(promptLibrary.prompts.data ?? [])
      .filter((item) => !item.retired)
      .map((item) => ({
        value: item.id,
        label: item.revision_id ? `${item.name} (published)` : `${item.name} (draft)`
      }))
  ]);

  const revisionBadge = $derived.by(() => {
    const rev = promptLibrary.loadedRevision?.id ?? promptLibrary.loadedPublication?.revision_id;
    if (!promptLibrary.loadedPublication) return null;
    if (!rev) return 'Draft';
    return promptLibrary.loadedRevision ? `Rev ${rev.slice(0, 8)}` : `Published ${rev.slice(0, 8)}`;
  });
</script>

{#if promptLibrary.canRead || promptLibrary.canManage}
  <div class="prompt-library-bar" class:compact data-testid="prompt-library-bar">
    <div class="prompt-bar-head">
      <span class="prompt-bar-title">Prompt library</span>
      {#if promptLibrary.canManage}
        <Button
          small
          busy={promptLibrary.loading}
          disabled={disabled || promptLibrary.loading}
          onclick={() => {
            promptLibrary.saveOpen = true;
          }}
        >
          <NavIcon name="export" size={13} />
          Save to prompt library
        </Button>
      {/if}
    </div>

    {#if promptLibrary.canRead}
      <div class="prompt-picker-row">
        <SelectField
          inline
          label="Saved prompt"
          value={promptLibrary.selectedPromptId}
          disabled={disabled || promptLibrary.loading}
          options={promptOptions}
          onchange={(event) => {
            void promptLibrary.loadPrompt(event.currentTarget.value);
          }}
        />
        {#if promptLibrary.loadedPublication}
          <Button
            small
            variant="quiet"
            busy={promptLibrary.loading}
            disabled={disabled || promptLibrary.loading}
            onclick={promptLibrary.clearPrompt}
          >
            Unlink
          </Button>
        {/if}
      </div>

      <QueryView
        query={promptLibrary.prompts}
        loading="Loading prompt library…"
        failure={errorMessage(promptLibrary.prompts.error, 'Saved prompts could not be loaded.')}
        retryLabel="Retry prompts"
        compact
      >
        {#if promptLibrary.prompts.data?.length === 0}
          <small class="prompt-empty-hint">No saved prompts in this workspace yet.</small>
        {/if}
      </QueryView>
    {/if}

    {#if promptLibrary.loadedPublication}
      <div class="prompt-meta" data-testid="loaded-prompt-meta">
        <span class="prompt-name">{promptLibrary.loadedPublication.name}</span>
        {#if revisionBadge}
          <StatusBadge label={revisionBadge} />
        {/if}
      </div>
    {/if}

    <FieldError id={`${id}-load-error`} message={promptLibrary.loadError} />
  </div>
{/if}

<style>
  .prompt-library-bar {
    display: grid;
    gap: 0.5rem;
    padding: 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
  }
  .prompt-library-bar.compact {
    padding: 0.625rem;
  }
  .prompt-bar-head {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }
  .prompt-bar-title {
    font-size: var(--text-control-sm);
    font-weight: 600;
  }
  .prompt-picker-row {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    min-width: 0;
  }
  .prompt-picker-row :global(select) {
    flex: 1 1 auto;
    min-width: 0;
    width: 100%;
  }
  .prompt-meta {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    font-size: var(--text-caption);
  }
  .prompt-name {
    font-weight: 600;
    color: var(--foreground);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .prompt-empty-hint {
    color: var(--foreground-muted);
  }
</style>
