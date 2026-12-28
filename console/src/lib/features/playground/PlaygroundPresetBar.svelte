<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { restoreFocusAfterUnmount } from '#lib/a11y/focusHandoff.js';
  import type { PlaygroundHistoryState } from './playgroundHistory.svelte';

  let {
    history,
    compact = false,
    disabled = false
  }: { history: PlaygroundHistoryState; compact?: boolean; disabled?: boolean } = $props();

  const id = $props.id();
  let barEl = $state<HTMLDivElement>();
  let saveDialogOpen = $state(false);
  let renameDialogOpen = $state(false);
  let nameDraft = $state('');
  let formError = $state('');

  const presetOptions = $derived([
    { value: '', label: history.presets.length > 0 ? 'Select a parameter preset…' : 'No saved presets yet' },
    ...history.presets.map((preset) => ({ value: preset.id, label: preset.name }))
  ]);

  function openSaveDialog() {
    nameDraft = '';
    formError = '';
    saveDialogOpen = true;
  }

  function openRenameDialog() {
    if (!history.activePreset) return;
    nameDraft = history.activePreset.name;
    formError = '';
    renameDialogOpen = true;
  }

  function handleSaveSubmit(event: SubmitEvent, close: () => void) {
    event.preventDefault();
    const trimmed = nameDraft.trim();
    if (!trimmed) {
      formError = 'Enter a preset name.';
      return;
    }
    const created = history.savePreset(trimmed);
    if (!created) {
      formError = 'Preset could not be saved to browser storage.';
      return;
    }
    nameDraft = '';
    formError = '';
    close();
  }

  function handleRenameSubmit(event: SubmitEvent, close: () => void) {
    event.preventDefault();
    const active = history.activePreset;
    if (!active) {
      close();
      return;
    }
    const trimmed = nameDraft.trim();
    if (!trimmed) {
      formError = 'Enter a preset name.';
      return;
    }
    const ok = history.renamePreset(active.id, trimmed);
    if (!ok) {
      formError = 'Preset could not be renamed.';
      return;
    }
    nameDraft = trimmed;
    formError = '';
    close();
  }

  function handleDeleteActive(origin?: Element | null) {
    const active = history.activePreset;
    if (!active) return;
    history.deletePreset(active.id);
    void restoreFocusAfterUnmount(() => barEl?.querySelector<HTMLElement>('select, button'), {
      origin,
      preventScroll: true
    });
  }
</script>

{#if history.canPersist}
  <div class="preset-bar" class:compact bind:this={barEl} data-testid="playground-preset-bar">
    <div class="preset-bar-head">
      <span class="preset-bar-title">Parameter presets</span>
      <Button small {disabled} onclick={openSaveDialog}>
        <NavIcon name="plus" size={13} />
        Save preset
      </Button>
    </div>

    <div class="preset-picker-row">
      <SelectField
        inline
        label="Parameter preset"
        value={history.activePresetId ?? ''}
        disabled={disabled || history.presets.length === 0}
        options={presetOptions}
        onchange={(event) => {
          const selectedId = event.currentTarget.value;
          if (selectedId) {
            history.applyPreset(selectedId);
          } else {
            history.activePresetId = null;
          }
        }}
      />
    </div>

    {#if history.activePreset}
      <div class="preset-actions" data-testid="active-preset-actions">
        <Button small variant="quiet" {disabled} onclick={openRenameDialog}>Rename</Button>
        <Button small variant="quiet" {disabled} onclick={(event) => handleDeleteActive(event.currentTarget)}>
          Delete
        </Button>
      </div>
    {/if}
  </div>
{/if}

{#if saveDialogOpen}
  <FormDialog
    title="Save parameter preset"
    description="Saves surface, temperature, top-p, max output tokens, routing preferences, response format, and tool configuration in this browser."
    busy={false}
    dirty={Boolean(nameDraft.trim())}
    onClose={() => {
      saveDialogOpen = false;
      formError = '';
    }}
  >
    {#snippet children(close)}
      <form class="stack" onsubmit={(event) => handleSaveSubmit(event, close)}>
        <InputField
          label="Preset name"
          bind:value={nameDraft}
          placeholder="Low temp JSON + MCP"
          autocomplete="off"
          required
          externalErrorId={formError ? `${id}-preset-error` : undefined}
        />
        <FieldError id={`${id}-preset-error`} message={formError} />
        <FormActions submit="Save preset" busy={false} busyLabel="Saving…">
          <Button variant="quiet" onclick={close}>Cancel</Button>
        </FormActions>
      </form>
    {/snippet}
  </FormDialog>
{/if}

{#if renameDialogOpen && history.activePreset}
  <FormDialog
    title="Rename parameter preset"
    busy={false}
    dirty={Boolean(history.activePreset && nameDraft.trim() !== history.activePreset.name)}
    onClose={() => {
      renameDialogOpen = false;
      formError = '';
    }}
  >
    {#snippet children(close)}
      <form class="stack" onsubmit={(event) => handleRenameSubmit(event, close)}>
        <InputField
          label="Preset name"
          bind:value={nameDraft}
          autocomplete="off"
          required
          externalErrorId={formError ? `${id}-rename-preset-error` : undefined}
        />
        <FieldError id={`${id}-rename-preset-error`} message={formError} />
        <FormActions submit="Save name" busy={false} busyLabel="Saving…">
          <Button variant="quiet" onclick={close}>Cancel</Button>
        </FormActions>
      </form>
    {/snippet}
  </FormDialog>
{/if}

<style>
  .preset-bar {
    display: grid;
    gap: 0.5rem;
    padding: 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
  }
  .preset-bar.compact {
    padding: 0.625rem;
  }
  .preset-bar-head {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }
  .preset-bar-title {
    font-size: var(--text-control-sm);
    font-weight: 600;
  }
  .preset-picker-row {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    min-width: 0;
  }
  .preset-picker-row :global(select) {
    flex: 1 1 auto;
    min-width: 0;
    width: 100%;
  }
  .preset-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.375rem;
  }
</style>
