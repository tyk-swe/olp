<script lang="ts">
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import { publicationKeys } from '#lib/domain/publications/api.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { executePublication, type PublicationLabel } from '#lib/features/agents/publications/publicationApi.js';
  import { ApiProblem, errorMessage } from '#lib/management/http.js';
  import type { PlaygroundState } from './playgroundState.svelte';
  import { playgroundToPromptDefinition } from './promptTemplate';

  let { playground, onClose }: { playground: PlaygroundState; onClose: () => void } = $props();

  const id = $props.id();
  const client = useQueryClient();
  const promptLibrary = $derived(playground.promptLibrary);
  const loaded = $derived(promptLibrary.loadedPublication);

  const canUpdateExisting = $derived(Boolean(loaded && promptLibrary.canUpdate));
  const canCreateNew = $derived(promptLibrary.canCreate);

  type SaveMode = 'update' | 'create';
  let saveMode = $state<SaveMode>('create');
  let name = $state('');
  let projectId = $state('');
  let publishAfterSave = $state(false);
  let targetLabel = $state<'' | PublicationLabel>('');
  let saving = $state(false);
  let reloading = $state(false);
  let error = $state('');
  let nameError = $state('');
  let projectError = $state('');
  let conflictDetected = $state(false);
  let initialized = false;
  let projectTouched = false;

  const projects = createQuery(() => ({ ...projectQueries.memberships(), enabled: promptLibrary.canManage }));

  $effect(() => {
    if (initialized) return;
    initialized = true;
    saveMode = canUpdateExisting ? 'update' : 'create';
    name = loaded?.name ?? '';
    projectId = loaded?.project_id ?? projects.data?.[0]?.id ?? '';
  });

  $effect(() => {
    if (saveMode === 'create' && !projectTouched && !projectId && projects.data?.[0]?.id) {
      projectId = projects.data[0].id;
      projectError = '';
    }
  });

  const modeItems = $derived([
    ...(canUpdateExisting ? [{ value: 'update', label: 'Update current draft' }] : []),
    ...(canCreateNew ? [{ value: 'create', label: 'Create new prompt' }] : [])
  ]);

  const projectOptions = $derived([
    { value: '', label: 'Choose a project…' },
    ...(projects.data ?? []).map((project) => ({ value: project.id, label: project.name }))
  ]);

  const labelOptions = [
    { value: '', label: 'Do not change labels' },
    { value: 'staging', label: 'staging' },
    { value: 'production', label: 'production' }
  ];

  const effectiveRevisionForLabel = $derived(
    publishAfterSave ? 'new' : saveMode === 'update' ? (loaded?.revision_id ?? '') : ''
  );

  const dirty = $derived(name.trim() !== (loaded?.name ?? '').trim() || publishAfterSave || targetLabel !== '');

  function isConflictError(cause: unknown): boolean {
    return cause instanceof ApiProblem && (cause.problem.status === 409 || cause.problem.status === 412);
  }

  async function reloadLatest() {
    if (reloading || saving) return;
    reloading = true;
    error = '';
    const latest = await promptLibrary.reloadLatestMetadata();
    reloading = false;
    if (latest) {
      conflictDetected = false;
      notify('Loaded latest server version. Your unsaved Playground edits were preserved.');
    } else {
      error = promptLibrary.loadError || 'Could not reload the latest server draft.';
    }
  }

  async function submitSave(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    if (saving || reloading) return;
    const form = event.currentTarget;
    error = '';
    nameError = '';
    projectError = '';
    conflictDetected = false;

    const trimmedName = name.trim();
    const effectiveProject = saveMode === 'update' ? (loaded?.project_id ?? projectId) : projectId;
    if (!trimmedName) {
      nameError = 'Enter a prompt name.';
    }
    if (!effectiveProject) {
      projectError = 'Choose a project for this prompt.';
    }
    if (nameError || projectError) {
      await focusFormError(form);
      return;
    }

    const activeInput =
      playground.viewMode === 'compare' && !playground.input.trim()
        ? playground.compare.followUpInput
        : playground.input;

    const promptDefinition = playgroundToPromptDefinition({
      systemPrompt: playground.systemPrompt,
      messages: playground.messages,
      input: activeInput,
      temperature: playground.temperature,
      topP: playground.topP,
      maxOutputTokens: playground.maxOutputTokens,
      existingSchema: saveMode === 'update' ? promptLibrary.activeSchema : null
    });

    if (promptDefinition.messages.length === 0) {
      error = 'Add a system prompt or at least one message before saving.';
      return;
    }

    saving = true;
    try {
      const saveReceipt = await executePublication(
        saveMode === 'update' && loaded
          ? {
              action: 'update',
              kind: 'prompts',
              observed: { id: loaded.id, etag: loaded.etag },
              input: { project_id: effectiveProject, name: trimmedName, prompt: promptDefinition }
            }
          : {
              action: 'create',
              kind: 'prompts',
              input: { project_id: effectiveProject, name: trimmedName, prompt: promptDefinition }
            },
        crypto.randomUUID()
      );

      if (saveReceipt.kind !== 'updated') return;
      let latest = saveReceipt.publication;
      let assignedLabel: PublicationLabel | undefined;

      if (publishAfterSave && promptLibrary.canPublish) {
        const publishReceipt = await executePublication(
          { action: 'publish', kind: 'prompts', observed: { id: latest.id, etag: latest.etag } },
          crypto.randomUUID()
        );
        if (publishReceipt.kind === 'updated') {
          latest = publishReceipt.publication;
        }
      }

      if (targetLabel && promptLibrary.canLabel && latest.revision_id) {
        const labelReceipt = await executePublication(
          {
            action: 'label',
            observed: { id: latest.id, etag: latest.etag },
            label: targetLabel,
            revision: latest.revision_id
          },
          crypto.randomUUID()
        );
        if (labelReceipt.kind === 'updated') {
          latest = labelReceipt.publication;
          assignedLabel = targetLabel;
        }
      }

      promptLibrary.syncSavedPublication(latest, assignedLabel);
      await client.invalidateQueries({ queryKey: publicationKeys.root });

      const notice = assignedLabel
        ? `Saved and published revision ${latest.revision_id} (${assignedLabel}).`
        : publishAfterSave && latest.revision_id
          ? `Saved and published revision ${latest.revision_id}.`
          : saveMode === 'update'
            ? `Updated prompt draft "${latest.name}".`
            : `Created prompt "${latest.name}".`;
      notify(notice);
      onClose();
    } catch (cause) {
      if (isConflictError(cause)) {
        conflictDetected = true;
        error = errorMessage(cause, 'This prompt was modified elsewhere. Reload the latest version before retrying.');
      } else {
        error = errorMessage(cause, 'Could not save the prompt.');
      }
    } finally {
      saving = false;
    }
  }
</script>

<FormDialog
  title="Save to prompt library"
  description="Persist your current system prompt, messages, variables, and default parameters."
  requiredLegend
  busy={saving || reloading}
  {dirty}
  {onClose}
>
  <form class="stack" novalidate onsubmit={submitSave}>
    {#if modeItems.length > 1}
      <SegmentedRadioGroup
        label="Save target"
        name="playground-save-prompt-mode"
        value={saveMode}
        items={modeItems}
        onChange={(value) => {
          if (value === 'update' || value === 'create') {
            saveMode = value;
            conflictDetected = false;
            error = '';
            nameError = '';
            projectError = '';
            if (value === 'update' && loaded) {
              name = loaded.name;
              projectId = loaded.project_id;
            }
          }
        }}
      />
    {/if}

    <InputField
      label="Prompt name"
      required
      error={nameError}
      bind:value={name}
      oninput={() => (nameError = '')}
      disabled={saving || reloading}
    />

    <SelectField
      label="Project"
      required
      error={projectError}
      disabled={saving || reloading || saveMode === 'update'}
      bind:value={projectId}
      onchange={() => {
        projectTouched = true;
        projectError = '';
      }}
      options={projectOptions}
    />

    {#if promptLibrary.canPublish}
      <CheckField
        label="Publish new revision after saving"
        bind:checked={publishAfterSave}
        disabled={saving || reloading}
      />
    {/if}

    {#if promptLibrary.canLabel && effectiveRevisionForLabel}
      <SelectField
        label="Assign label (optional)"
        bind:value={targetLabel}
        disabled={saving || reloading}
        options={labelOptions}
      />
    {/if}

    {#if conflictDetected}
      <Callout tone="warning" title="Version conflict detected">
        Another change updated this prompt on the server. Reload the latest server version to refresh its ETag without
        losing your unsaved edits in Playground.
        {#snippet actions()}
          <Button small busy={reloading} disabled={saving || reloading} onclick={reloadLatest}>
            Reload latest version
          </Button>
        {/snippet}
      </Callout>
    {/if}

    <FieldError id={`${id}-save-error`} message={error} />

    <div class="dialog-actions">
      <Button variant="primary" type="submit" busy={saving} disabled={saving || reloading}>
        {saving ? 'Saving…' : saveMode === 'update' ? 'Update draft' : 'Create prompt'}
      </Button>
      <Button variant="quiet" disabled={saving || reloading} onclick={onClose}>Cancel</Button>
    </div>
  </form>
</FormDialog>

<style>
  .dialog-actions {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    padding-top: 0.5rem;
  }
</style>
