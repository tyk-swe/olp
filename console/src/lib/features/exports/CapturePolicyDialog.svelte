<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { untrack } from 'svelte';
  import { useQueryClient } from '@tanstack/svelte-query';
  import type { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { errorMessage } from '#lib/management/http.js';
  import { CAPTURE_PARTS, CAPTURE_REDACTOR_TYPES } from '#lib/management/enums.js';
  import type { components } from '#lib/management/schema.js';
  import ProjectScopeField from '#lib/domain/projects/ProjectScopeField.svelte';
  import { stateTitle } from '#lib/format.js';
  import CaptureExpiryField from './CaptureExpiryField.svelte';
  import { createCapturePolicy, updateCapturePolicy, type CapturePolicy, type CaptureSinkOption } from './api';
  import { capturePolicyDraft, validateCapturePolicy, type CapturePolicyField } from './capturePolicyDraft';
  import { observabilityKeys } from './observabilityKeys';

  type RedactorOption = components['schemas']['GuardrailResponse'];

  let {
    action,
    editingPolicy,
    canManageInstallation,
    sinkOptions,
    redactors,
    canMutate,
    onClose,
    saved
  }: {
    action: ReturnType<typeof useMutation<CapturePolicyField>>;
    editingPolicy: CapturePolicy | null;
    canManageInstallation: boolean;
    sinkOptions: CaptureSinkOption[];
    redactors: RedactorOption[];
    canMutate: (project: string | null | undefined) => boolean;
    onClose: () => void;
    saved: (updated: boolean) => void;
  } = $props();

  const id = $props.id();
  const includeErrorId = `${id}-include-error`;
  const client = useQueryClient();
  const draft = $state(capturePolicyDraft(untrack(() => editingPolicy)));
  const eligibleRedactors = $derived(
    redactors.filter(
      (detector) =>
        detector.active_revision_id &&
        !detector.retired_at &&
        (CAPTURE_REDACTOR_TYPES as readonly string[]).includes(detector.type) &&
        (!draft.project || detector.project_id === draft.project)
    )
  );
  const sinkChoices = $derived(
    sinkOptions.map((option) => ({ value: option.export_sink_id, label: `${option.name} (${option.type})` }))
  );

  function addRedactor() {
    const name = draft.redactorName.trim();
    if (!name || draft.redactors.some((value) => value.toLowerCase() === name.toLowerCase())) return;
    if (draft.redactors.length >= 128) return;
    draft.redactors = [...draft.redactors, name];
    draft.redactorName = '';
  }

  function moveRedactor(index: number, direction: number) {
    draft.redactors = draft.redactors.map((name, position) =>
      position === index
        ? draft.redactors[index + direction]
        : position === index + direction
          ? draft.redactors[index]
          : name
    );
  }

  function toggleInclude(part: CapturePolicy['include'][number]) {
    draft.include = draft.include.includes(part)
      ? draft.include.filter((value) => value !== part)
      : [...draft.include, part];
  }

  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    const current = editingPolicy;
    if (!canMutate(current ? current.project_id : draft.project || null)) return;
    const checked = validateCapturePolicy($state.snapshot(draft), current, !canManageInstallation);
    if (!action.check(checked)) return focusFormError(form);
    const accept = async () => {
      saved(Boolean(current));
      await client.invalidateQueries({ queryKey: observabilityKeys.capturePolicies() }, { throwOnError: true });
    };
    const feedback = {
      key: 'save',
      failure: (cause: unknown, stage: 'send' | 'accept') =>
        stage === 'accept'
          ? `Saved, but the list could not be refreshed. ${errorMessage(cause)}`
          : errorMessage(
              cause,
              current ? 'The capture policy could not be updated.' : 'The capture policy could not be created.'
            )
    };
    const accepted = current
      ? await action.run(() => updateCapturePolicy(current, checked.value.update), accept, feedback)
      : await action.submit(checked.value.create, createCapturePolicy, accept, feedback);
    if (!accepted) await focusFormError(form);
  }

  function closeRequested() {
    if (!action.busy) action.reset();
    return true;
  }
</script>

{#snippet redactorButton(label: string, ariaLabel: string, disabled: boolean, act: () => void)}
  <Button small variant="quiet" aria-label={ariaLabel} {disabled} onclick={act}>{label}</Button>
{/snippet}

<Dialog
  title={editingPolicy ? 'Edit capture policy' : 'New capture policy'}
  description="Choose which prompts and responses are captured and how they are redacted."
  placement="side"
  canClose={closeRequested}
  {onClose}
>
  {#snippet children(close)}
    <form novalidate onsubmit={submit}>
      <fieldset disabled={action.busy}>
        <div class="form-grid">
          <ProjectScopeField
            id="policy-project"
            bind:value={draft.project}
            unassigned={canManageInstallation}
            disabled={!!editingPolicy}
          />
          <InputField
            label="Route"
            error={action.fieldErrors.route}
            placeholder="Optional route slug"
            disabled={!!editingPolicy}
            bind:value={draft.route}
          />
          <SelectField
            label="Sink"
            error={action.fieldErrors.sink}
            required
            options={[{ value: '', label: 'Choose an installation sink', disabled: true }, ...sinkChoices]}
            bind:value={draft.sink}
          />
          <InputField
            label="Sample ratio"
            error={action.fieldErrors.ratio}
            required
            placeholder="0.25"
            bind:value={draft.ratio}
          />
          <fieldset class="form-field">
            <legend>Include</legend>
            {#each CAPTURE_PARTS as part (part)}
              <CheckField
                label={stateTitle(part)}
                checked={draft.include.includes(part)}
                aria-invalid={action.fieldErrors.include ? 'true' : undefined}
                aria-describedby={action.fieldErrors.include ? includeErrorId : undefined}
                onchange={() => toggleInclude(part)}
              />
            {/each}
            {#if action.fieldErrors.include}<p class="field-error" id={includeErrorId}>
                {action.fieldErrors.include}
              </p>{/if}
          </fieldset>
          <fieldset class="form-field full">
            <legend>Redactors in order</legend>
            <label for="policy-redactor">Local detector name</label>
            <input
              id="policy-redactor"
              list="capture-redactor-options"
              bind:value={draft.redactorName}
              placeholder="Choose or enter a detector name"
            />
            <datalist id="capture-redactor-options">
              {#each eligibleRedactors as detector (detector.id)}
                <option value={detector.name}>{detector.type} · {detector.project_id}</option>
              {/each}
            </datalist>
            <div class="add">
              <Button
                small
                disabled={!draft.redactorName.trim() || draft.redactors.length >= 128}
                onclick={addRedactor}
              >
                Add redactor
              </Button>
            </div>
            <ol>
              {#each draft.redactors as name, index (name)}
                <li>
                  <span>{name}</span>
                  {@render redactorButton('Up', `Move ${name} up`, index === 0, () => moveRedactor(index, -1))}
                  {@render redactorButton('Down', `Move ${name} down`, index === draft.redactors.length - 1, () =>
                    moveRedactor(index, 1)
                  )}
                  {@render redactorButton('Remove', `Remove ${name}`, false, () => {
                    draft.redactors = draft.redactors.filter((_, position) => position !== index);
                  })}
                </li>
              {/each}
            </ol>
            <p class="section-help">
              Names resolve in the policy project, or the route's project when no project is selected. Empty means
              unredacted capture.
            </p>
            {#if editingPolicy}
              <p class="section-help">
                Other edits preserve pinned revisions. Changing this list adopts active revisions for every selected
                detector.
              </p>
              <div class="add">
                <Button
                  small
                  variant="quiet"
                  disabled={draft.refreshRedactors || !draft.redactors.length}
                  onclick={() => {
                    draft.refreshRedactors = true;
                  }}
                >
                  Refresh pinned revisions on save
                </Button>
              </div>
              {#if draft.refreshRedactors}<p role="status">Saving will adopt the active detector revisions.</p>{/if}
              <ul aria-label="Pinned redactor revisions">
                {#each editingPolicy.redactor_revisions ?? [] as pin (pin.revision_id)}
                  <li>{pin.name} · revision {pin.revision} <span class="mono">{pin.revision_id}</span></li>
                {/each}
              </ul>
            {/if}
          </fieldset>
          <InputField label="Key IDs" placeholder="Optional comma-separated UUIDs" bind:value={draft.keyIds} />
          <InputField
            label="End-user digests"
            placeholder="Optional comma-separated digests"
            bind:value={draft.endUsers}
          />
          <InputField label="Max bytes" inputmode="numeric" required bind:value={draft.maxBytes} />
          <CaptureExpiryField
            current={editingPolicy?.expires_at}
            onChange={(expiry) => {
              draft.expiry = expiry;
            }}
          />
          <CheckField label="Enabled" bind:checked={draft.enabled} />
        </div>
      </fieldset>
      <FormErrorSummary message={action.error} />
      <FormActions
        sticky
        submit={editingPolicy ? 'Save capture policy' : 'Create capture policy'}
        busyLabel="Saving…"
        busy={action.busy}
        disabled={!draft.sink || !draft.ratio.trim() || !draft.include.length}
        onCancel={close}
      />
    </form>
  {/snippet}
</Dialog>

<style>
  form :global(.form-actions.is-sticky) {
    margin-top: 1rem;
  }
  legend {
    margin-bottom: 0.375rem;
    font-weight: 500;
  }

  li {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
    overflow-wrap: anywhere;
  }

  .add {
    justify-self: start;
  }
</style>
