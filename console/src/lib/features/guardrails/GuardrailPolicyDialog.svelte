<script lang="ts">
  import { untrack } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import ConfirmDialog from '#lib/components/ConfirmDialog.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { hasChanges } from '#lib/editing/unsavedChanges.js';
  import { formProblem } from '#lib/editing/validation.js';
  import { stateTitle } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import { GUARDRAIL_ACTIONS, GUARDRAIL_PHASES } from '#lib/management/enums.js';
  import type { Definition } from '#lib/domain/guardrails/api.js';
  import { activatePolicy, savePolicy as savePolicyAPI, type Policy } from './api';
  import { policyServerFields, type PolicyDraft, type PolicyField } from './policyDraft';

  let {
    refresh,
    policyEditor,
    selectedPolicy = $bindable(),
    definitions,
    projects,
    draft = $bindable(),
    onClose
  }: {
    refresh: (current: () => boolean) => Promise<void>;
    policyEditor: number;
    selectedPolicy: Policy | null;
    definitions: Definition[];
    projects: readonly { id: string; name: string }[];
    draft: PolicyDraft;
    onClose: () => void;
  } = $props();

  const id = $props.id();
  const activationNoticeId = `${id}-activation-notice`;
  const saveMutation = useMutation<PolicyField>();
  const activateMutation = useMutation();
  const busy = $derived(saveMutation.busy || activateMutation.busy);
  let baseline = $state.raw<PolicyDraft>(untrack(() => $state.snapshot(draft)));
  let lastEditor = untrack(() => policyEditor);
  $effect(() => {
    if (policyEditor !== lastEditor) {
      lastEditor = policyEditor;
      baseline = $state.snapshot(draft);
    }
  });
  const dirty = $derived(hasChanges(baseline, $state.snapshot(draft)));
  const error = $derived(saveMutation.error || activateMutation.error);
  const phaseOptions = GUARDRAIL_PHASES.map((value) => ({ value, label: stateTitle(value) }));
  const actionOptions = GUARDRAIL_ACTIONS.map((value) => ({ value, label: stateTitle(value) }));
  const projectOptions = $derived(projects.map((value) => ({ value: value.id, label: value.name })));
  const projectDefinitions = $derived(definitions.filter((value) => value.project_id === draft.project));
  let formEl = $state<HTMLFormElement>();
  let pendingProject = $state<string | null>(null);

  function handleProjectChange(nextProject: string) {
    if (nextProject === draft.project) return;
    if (selectedPolicy || !draft.entries.length) {
      draft.project = nextProject;
      return;
    }
    pendingProject = nextProject;
  }

  function removeEntry(index: number, origin?: Element | null) {
    draft.entries = draft.entries.filter((_, position) => position !== index);
    void focusAfterRemoval({
      index,
      origin,
      container: () => formEl,
      getItems: () => formEl?.querySelectorAll<HTMLButtonElement>('[data-remove-entry]'),
      fallback: '[data-add-guardrail]'
    });
  }

  function chooseDefinition(index: number, id: string) {
    const definition = definitions.find((value) => value.id === id);
    if (!definition) return;
    draft.entries = draft.entries.map((entry, position) =>
      position === index ? { ...entry, guardrail_id: id, revision_id: definition.revision_id } : entry
    );
  }

  async function savePolicy(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    if (busy) return;
    activateMutation.dismiss();
    const form = event.currentTarget;
    const submitted = $state.snapshot(draft);
    const { project, ...body } = submitted;
    const allowedIds = new Set(projectDefinitions.map((value) => value.id));
    if (body.entries.some((entry) => !allowedIds.has(entry.guardrail_id))) {
      saveMutation.check(
        formProblem('Each guardrail entry must belong to the selected project. Remove or replace mismatched entries.')
      );
      await focusFormError(form);
      return;
    }
    const editor = policyEditor;
    const accepted = await saveMutation.submit(
      { selected: selectedPolicy, project, body },
      (value, requestId) => savePolicyAPI(value.selected, value.project, value.body, requestId),
      async (saved, current) => {
        if (!current()) return;
        if (editor === policyEditor) {
          selectedPolicy = saved;
          baseline = submitted;
          notify('Policy draft saved');
        }
        await refresh(current);
      },
      { key: 'policy', serverFields: policyServerFields, failure: (cause) => errorMessage(cause) }
    );
    if (!accepted) await focusFormError(form);
  }

  async function activatePolicyRevision(close: () => void) {
    const policy = selectedPolicy;
    if (!policy || busy || dirty) return;
    saveMutation.dismiss();
    let activated = false;
    await activateMutation.submit(
      policy,
      (input, requestId) => activatePolicy(input, requestId),
      async (_, current) => {
        if (!current()) return;
        activated = true;
        notify('Policy activated. Existing attachments keep their pinned revision');
        await refresh(current);
      },
      { key: 'activate', failure: (cause) => errorMessage(cause) }
    );
    if (activated) close();
  }
</script>

<FormDialog
  title={selectedPolicy ? selectedPolicy.name : 'New policy'}
  placement="side"
  size="wide"
  requiredLegend
  {dirty}
  {busy}
  {onClose}
>
  {#snippet children(close)}
    <form class="stack" bind:this={formEl} onsubmit={savePolicy}>
      <div class="form-grid">
        <InputField
          label="Name"
          error={saveMutation.fieldErrors.name}
          required
          maxlength={100}
          bind:value={draft.name}
        />
        <SelectField
          label="Project"
          error={saveMutation.fieldErrors.project}
          required
          disabled={!!selectedPolicy}
          placeholder="Choose a project"
          options={projectOptions}
          bind:value={() => draft.project, handleProjectChange}
          onchange={(event) => {
            if (event.currentTarget.value !== draft.project) event.currentTarget.value = draft.project;
          }}
        />
      </div>
      {#if draft.entries.length}
        <ol class="stack">
          {#each draft.entries as entry, i (i)}
            <li class="card entry stack">
              <div class="form-grid">
                <SelectField
                  full
                  label="Guardrail"
                  required
                  value={entry.guardrail_id}
                  placeholder="Choose a definition"
                  options={projectDefinitions.map((value) => ({
                    value: value.id,
                    label: `${value.name} · Revision ${value.revision}`
                  }))}
                  onchange={(event) => chooseDefinition(i, event.currentTarget.value)}
                />
                <SelectField label="Phase" options={phaseOptions} bind:value={entry.phase} />
                <SelectField label="Action" options={actionOptions} bind:value={entry.action} />
              </div>
              <div class="entry-options">
                <CheckField label="Monitor only" bind:checked={entry.monitor} />
                <CheckField label="Mandatory" bind:checked={entry.mandatory} />
                <div class="remove-entry">
                  <Button
                    small
                    variant="quiet"
                    data-remove-entry
                    onclick={(event) => removeEntry(i, event.currentTarget)}
                  >
                    Remove entry {i + 1}
                  </Button>
                </div>
              </div>
            </li>
          {/each}
        </ol>
      {/if}
      <div class="self-start">
        <Button
          data-add-guardrail
          onclick={() => {
            draft.entries = [
              ...draft.entries,
              { guardrail_id: '', revision_id: '', phase: 'input', action: 'block', monitor: false, mandatory: true }
            ];
          }}
        >
          Add guardrail
        </Button>
      </div>
      <FormErrorSummary message={error} />
      {#if selectedPolicy && dirty}
        <div id={activationNoticeId}>
          <Callout tone="warning">
            Unsaved changes. Save the policy draft to create a new revision before activating.
          </Callout>
        </div>
      {/if}
      <FormActions sticky submit="Save policy draft" busy={saveMutation.busy} disabled={busy}>
        {#if selectedPolicy}<Button
            busy={activateMutation.busy}
            disabled={busy || dirty}
            aria-describedby={dirty ? activationNoticeId : undefined}
            onclick={() => activatePolicyRevision(close)}
          >
            Activate revision
          </Button>{/if}
      </FormActions>
    </form>
  {/snippet}
</FormDialog>

{#if pendingProject !== null}
  {@const targetProject = pendingProject}
  <ConfirmDialog
    title="Change project and clear guardrails?"
    body="Switching projects will remove the guardrail entries currently in this policy draft."
    confirmLabel="Clear entries and switch"
    danger
    onSettle={(confirmed) => {
      if (confirmed) {
        draft.project = targetProject;
        draft.entries = [];
      }
    }}
    onClose={() => {
      pendingProject = null;
    }}
  />
{/if}

<style>
  .entry {
    padding: var(--pad-card);
  }

  .entry-options {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space);
  }

  .remove-entry {
    margin-left: auto;
  }
</style>
