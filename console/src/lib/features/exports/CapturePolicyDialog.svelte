<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TruncatedValue from '#lib/components/TruncatedValue.svelte';
  import { FIELDS } from '#lib/copy/glossary.js';
  import { apiKeyOptions, routeSlugOptions } from '#lib/domain/options.js';
  import { untrack } from 'svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import type { useMutation } from '#lib/editing/action.svelte.js';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { hasChanges } from '#lib/editing/unsavedChanges.js';
  import { CAPTURE_PARTS, CAPTURE_REDACTOR_TYPES } from '#lib/management/enums.js';
  import type { components } from '#lib/management/schema.js';
  import { guardrailTypeLabel } from '#lib/domain/guardrails/labels.js';
  import { projectQueries } from '#lib/domain/projects/api.js';
  import ProjectScopeField from '#lib/domain/projects/ProjectScopeField.svelte';
  import { stateTitle } from '#lib/format.js';
  import CaptureExpiryField from './CaptureExpiryField.svelte';
  import { createCapturePolicy, updateCapturePolicy, type CapturePolicy, type CaptureSinkOption } from './api';
  import { capturePolicyDraft, validateCapturePolicy, type CapturePolicyField } from './capturePolicyDraft';
  import { observabilityKeys } from './api';
  import { captureSinkOptionLabel } from './presentation';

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
  let redactorsSectionEl = $state<HTMLFieldSetElement>();
  const client = useQueryClient();
  const memberships = createQuery(projectQueries.memberships);
  const initial = capturePolicyDraft(untrack(() => editingPolicy));
  const draft = $state(capturePolicyDraft(untrack(() => editingPolicy)));
  const dirty = $derived(hasChanges(initial, $state.snapshot(draft)));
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
    sinkOptions.map((option) => ({ value: option.export_sink_id, label: captureSinkOptionLabel(option) }))
  );

  function redactorSuggestionLabel(detector: RedactorOption): string {
    const typeLabel = guardrailTypeLabel(detector.type);
    const projectName = memberships.data?.find((item) => item.id === detector.project_id)?.name;
    return projectName ? `${typeLabel} · ${projectName}` : typeLabel;
  }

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

  function removeRedactor(index: number, origin?: Element | null) {
    draft.redactors = draft.redactors.filter((_, position) => position !== index);
    void focusAfterRemoval({
      index,
      origin,
      container: () => redactorsSectionEl,
      getItems: () => redactorsSectionEl?.querySelectorAll<HTMLButtonElement>('[data-remove-redactor]'),
      fallback: '#policy-redactor'
    });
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
      serverFields: { max_bytes: 'maxBytes' } as const,
      key: 'save',
      acceptPrefix: 'Saved, but the list could not be refreshed.',
      fallback: current ? 'The capture policy could not be updated.' : 'The capture policy could not be created.'
    };
    const accepted = current
      ? await action.run(() => updateCapturePolicy(current, checked.value.update), accept, feedback)
      : await action.submit(checked.value.create, createCapturePolicy, accept, feedback);
    if (!accepted) await focusFormError(form);
  }

  function handleClose() {
    if (!action.busy) action.reset();
    onClose();
  }
</script>

{#snippet redactorButton(label: string, ariaLabel: string, disabled: boolean, act: () => void)}
  <Button small variant="quiet" aria-label={ariaLabel} {disabled} onclick={act}>{label}</Button>
{/snippet}

<FormDialog
  title={editingPolicy ? 'Edit capture policy' : 'New capture policy'}
  placement="side"
  requiredLegend
  {dirty}
  busy={action.busy}
  onClose={handleClose}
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
          <FormField label="Route" error={action.fieldErrors.route}>
            {#snippet control(attributes)}
              <EntityPicker
                {...attributes}
                source={routeSlugOptions}
                emptyLabel="All routes"
                disabled={!!editingPolicy}
                bind:value={draft.route}
              />
            {/snippet}
          </FormField>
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
            <FieldError id={includeErrorId} message={action.fieldErrors.include} />
          </fieldset>
          <fieldset class="form-field full" bind:this={redactorsSectionEl}>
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
                <option value={detector.name}>{redactorSuggestionLabel(detector)}</option>
              {/each}
            </datalist>
            <div class="self-start">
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
                  <Button
                    small
                    variant="quiet"
                    data-remove-redactor
                    aria-label={`Remove ${name}`}
                    onclick={(event) => removeRedactor(index, event.currentTarget)}
                  >
                    Remove
                  </Button>
                </li>
              {/each}
            </ol>
            <p class="section-help">Blank captures unredacted. Changes adopt active detector revisions.</p>
            {#if editingPolicy}
              <div class="self-start">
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
                  <li>
                    <TruncatedValue
                      value={pin.revision_id}
                      display={`${pin.name} · revision ${pin.revision}`}
                      label={`${pin.name} revision ${pin.revision} ID`}
                      valueMono
                    />
                  </li>
                {/each}
              </ul>
            {/if}
          </fieldset>
          <FormField label="API keys">
            {#snippet control(attributes)}
              <EntityPicker
                {...attributes}
                multiple
                source={apiKeyOptions}
                emptyLabel="All API keys"
                bind:value={draft.keyIds}
              />
            {/snippet}
          </FormField>
          <InputField
            label={FIELDS.endUserHashes.label}
            placeholder={FIELDS.endUserHashes.placeholder}
            hint={FIELDS.endUserHashes.hint}
            bind:value={draft.endUsers}
          />
          <InputField
            label="Max bytes"
            error={action.fieldErrors.maxBytes}
            inputmode="numeric"
            required
            bind:value={draft.maxBytes}
          />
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
</FormDialog>

<style>
  li {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
    overflow-wrap: anywhere;
  }
</style>
