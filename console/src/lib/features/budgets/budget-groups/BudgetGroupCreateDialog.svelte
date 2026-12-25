<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { limitTemplateOptions } from '#lib/domain/options.js';
  import ProjectScopeField from '#lib/domain/projects/ProjectScopeField.svelte';
  import type { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { hasChanges } from '#lib/editing/unsavedChanges.js';
  import { costBasisLabels, enforcementModeLabels, limitFields } from '../limitForm.js';
  import type { createBudgetGroup } from './api.js';
  import { budgetGroupDraft, validateNewBudgetGroup, type BudgetGroupField } from './budgetGroupDraft';

  type BudgetGroupInput = Parameters<typeof createBudgetGroup>[0];

  let {
    action,
    projectId = '',
    onClose,
    onSubmit
  }: {
    action: ReturnType<typeof useMutation<BudgetGroupField>>;
    projectId?: string;
    onClose: () => void;
    onSubmit: (input: BudgetGroupInput) => Promise<boolean>;
  } = $props();

  const initial = budgetGroupDraft();
  const draft = $state(budgetGroupDraft());
  const dirty = $derived(hasChanges(initial, $state.snapshot(draft)));
  const effectiveProjectId = $derived((draft.project_id || projectId).trim());
  const rateFields = limitFields.filter((field) => field.numeric);
  const costFields = [
    { key: 'daily_cost_limit', label: 'Daily cost limit', example: '10.00' },
    { key: 'weekly_cost_limit', label: 'Weekly cost limit', example: '100.00' },
    { key: 'monthly_cost_limit', label: 'Monthly cost limit', example: '100.00' }
  ] as const;

  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    if (action.busy || !draft.name.trim()) return;
    const checked = validateNewBudgetGroup($state.snapshot(draft));
    if (!action.check(checked)) return focusFormError(form);
    if (await onSubmit(checked.value)) return onClose();
    await focusFormError(form);
  }
</script>

<Dialog title="New budget group" placement="side" {dirty} busy={action.busy} dismissOnBackdrop={false} {onClose}>
  {#snippet children(close)}
    <form onsubmit={submit}>
      <fieldset class="stack" disabled={action.busy}>
        <FormErrorSummary message={action.error} />
        <div class="form-grid">
          <InputField label="Group name" error={action.fieldErrors.name} bind:value={draft.name} required />
          <ProjectScopeField id="group-project" bind:value={draft.project_id} />
          {#if effectiveProjectId}
            <FormField label="Limit template" error={action.fieldErrors.limit_template}>
              {#snippet control(attributes)}
                {#key effectiveProjectId}
                  <EntityPicker
                    {...attributes}
                    source={limitTemplateOptions(effectiveProjectId)}
                    emptyLabel="Choose a limit template"
                    allowCustom
                    disabled={action.busy}
                    manualLabel="Enter template name"
                    manualPlaceholder="Template name"
                    bind:value={draft.limit_template}
                  />
                {/key}
              {/snippet}
            </FormField>
          {:else}
            <InputField
              label="Limit template"
              error={action.fieldErrors.limit_template}
              bind:value={draft.limit_template}
              maxlength={100}
            />
          {/if}
          {#each rateFields as { key, label } (key)}<InputField
              {label}
              error={action.fieldErrors[key]}
              bind:value={draft[key]}
              inputmode="numeric"
            />{/each}
          {#each costFields as { key, label, example } (key)}<InputField
              {label}
              error={action.fieldErrors[key]}
              inputmode="decimal"
              placeholder={example}
              bind:value={draft[key]}
            />{/each}
          <SelectField
            label="Budget basis"
            error={action.fieldErrors.cost_basis}
            options={costBasisLabels}
            bind:value={draft.cost_basis}
          />
          <SelectField
            label="Enforcement mode"
            error={action.fieldErrors.enforcement_mode}
            options={enforcementModeLabels}
            bind:value={draft.enforcement_mode}
          />
        </div>
        <div class="form-actions">
          <Button onclick={close}>Cancel</Button>
          <Button type="submit" variant="primary" busy={action.busy} disabled={!draft.name.trim()}>
            {action.busy ? 'Creating…' : 'Create group'}
          </Button>
        </div>
      </fieldset>
    </form>
  {/snippet}
</Dialog>
