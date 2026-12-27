<script lang="ts">
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import { limitTemplateOptions } from '#lib/domain/options.js';
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import ProjectScopeField from '#lib/domain/projects/ProjectScopeField.svelte';
  import type { BudgetGroup } from '#lib/domain/budget-groups/api.js';
  import type { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { hasChanges } from '#lib/editing/unsavedChanges.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { costBasisLabels, enforcementModeLabels, limitFields } from '../limitForm.js';
  import InlineThresholdAlerts from '../InlineThresholdAlerts.svelte';
  import type { InlineAlertsPlan } from '../inlineAlerts.js';
  import { useInlineAlerts } from '../inlineAlerts.svelte.js';
  import type { CreateBudgetGroupInput, UpdateBudgetGroupInput } from './api.js';
  import {
    budgetGroupDraft,
    validateBudgetGroupChange,
    validateNewBudgetGroup,
    type BudgetGroupField
  } from './budgetGroupDraft';

  type BudgetGroupSubmitPayload =
    | { readonly kind: 'create'; readonly input: CreateBudgetGroupInput; readonly alerts: InlineAlertsPlan | null }
    | {
        readonly kind: 'update';
        readonly group: BudgetGroup;
        readonly input: UpdateBudgetGroupInput;
        readonly alerts: InlineAlertsPlan | null;
      };

  let {
    editing = null,
    action,
    onClose,
    onSubmit
  }: {
    editing?: BudgetGroup | null;
    action: ReturnType<typeof useMutation<BudgetGroupField>>;
    onClose: () => void;
    onSubmit: (payload: BudgetGroupSubmitPayload) => Promise<boolean>;
  } = $props();

  const access = useRole();
  const canManage = $derived(access.allows('POST /api/v1/budget-groups'));

  const isEdit = $derived(Boolean(editing));
  let initial = $state(budgetGroupDraft());
  let draft = $state(budgetGroupDraft());
  let initialized = $state(false);
  let lastEditingEtag = $state('');

  const scopeProjectId = $derived(editing ? (editing.project_id ?? null) : draft.project_id || null);
  const alerts = useInlineAlerts({
    subjectKind: () => 'budget_group',
    subjectId: () => editing?.id ?? '',
    projectId: () => scopeProjectId,
    canManage: () => canManage,
    isCreate: () => !editing
  });

  $effect(() => {
    if (!initialized) {
      initialized = true;
      const seed = budgetGroupDraft(editing ?? undefined);
      initial = seed;
      draft = { ...seed };
      lastEditingEtag = editing?.etag ?? '';
      return;
    }
    if (editing && editing.etag !== lastEditingEtag) {
      lastEditingEtag = editing.etag;
      initial = budgetGroupDraft(editing);
    }
  });

  const dirty = $derived(hasChanges(initial, $state.snapshot(draft)) || alerts.dirty);

  const rateFields = limitFields.filter((field) => field.kind === 'numeric');
  const costFields = [
    { key: 'daily_cost_limit', label: 'Daily cost limit', example: '10.00' },
    { key: 'weekly_cost_limit', label: 'Weekly cost limit', example: '100.00' },
    { key: 'monthly_cost_limit', label: 'Monthly cost limit', example: '100.00' }
  ] as const;

  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    if (action.busy || !draft.name.trim()) return;
    alerts.clearErrors();

    const snapshot = $state.snapshot(draft);
    const currentEditing = editing;
    const checked = currentEditing ? validateBudgetGroupChange(snapshot) : validateNewBudgetGroup(snapshot);
    const groupValid = action.check(checked);

    if (!alerts.validate()) return focusFormError(form);

    if (!groupValid || !checked.ok) return focusFormError(form);

    const alertsPlan = alerts.buildPlan();

    const saved = currentEditing
      ? await onSubmit({
          kind: 'update',
          group: currentEditing,
          input: checked.value as UpdateBudgetGroupInput,
          alerts: alertsPlan
        })
      : await onSubmit({ kind: 'create', input: checked.value as CreateBudgetGroupInput, alerts: alertsPlan });

    if (saved) return onClose();
    await focusFormError(form);
  }
</script>

<FormDialog
  title={isEdit ? 'Edit budget group' : 'New budget group'}
  placement="side"
  requiredLegend
  {dirty}
  busy={action.busy}
  dismissOnBackdrop={false}
  {onClose}
>
  {#snippet badge()}
    {#if draft.enforcement_mode === 'soft'}
      <StatusBadge label="Soft cap" tone="warning" />
    {/if}
  {/snippet}
  {#snippet children(close)}
    <form class="drawer-form" onsubmit={submit} novalidate>
      <fieldset class="drawer-sections" disabled={action.busy}>
        <FormErrorSummary message={action.error || alerts.error} />

        <section class="drawer-section" aria-labelledby="group-identity-heading">
          <h3 id="group-identity-heading" class="drawer-section-title">Identity and limits</h3>
          <InputField label="Group name" error={action.fieldErrors.name} bind:value={draft.name} required />

          {#if isEdit}
            <div class="form-field">
              <span class="readonly-label">Project</span>
              <div class="readonly-box">{editing?.project_name ?? 'Installation-wide'}</div>
            </div>
          {:else}
            <ProjectScopeField id="group-project" bind:value={draft.project_id} />
          {/if}

          <div class="cost-grid">
            {#each costFields as { key, label, example } (key)}
              <InputField
                {label}
                error={action.fieldErrors[key]}
                inputmode="decimal"
                placeholder={example}
                bind:value={draft[key]}
              />
            {/each}
          </div>

          {#if scopeProjectId}
            <FormField label="Limit template" error={action.fieldErrors.limit_template}>
              {#snippet control(attributes)}
                {#key scopeProjectId}
                  <EntityPicker
                    {...attributes}
                    source={limitTemplateOptions(scopeProjectId)}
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

          <div class="rate-grid">
            {#each rateFields as { key, label } (key)}
              <InputField {label} error={action.fieldErrors[key]} bind:value={draft[key]} inputmode="numeric" />
            {/each}
          </div>
        </section>

        <section class="drawer-section" aria-labelledby="group-policy-heading">
          <h3 id="group-policy-heading" class="drawer-section-title">Policy</h3>
          <div class="policy-grid">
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
          <p class="section-help">
            {draft.enforcement_mode === 'soft'
              ? 'Requests proceed past the limit; spend still accrues and alerts fire.'
              : 'Requests are rejected with HTTP 429 once the limit is reached.'}
          </p>
        </section>

        {#if alerts.canRead}
          <InlineThresholdAlerts
            bind:rows={alerts.rows}
            destinations={alerts.scopedDestinations}
            editable={alerts.canEdit}
            busy={action.busy}
            loading={alerts.loading}
            unavailable={alerts.unavailable}
            error={alerts.loadError}
            retrying={alerts.retrying}
            onRetry={alerts.retry}
            rowErrors={alerts.rowErrors}
          />
        {/if}

        <div class="form-actions is-sticky">
          <Button onclick={close}>Cancel</Button>
          <Button type="submit" variant="primary" busy={action.busy} disabled={!draft.name.trim()}>
            {action.busy ? (isEdit ? 'Saving…' : 'Creating…') : isEdit ? 'Save changes' : 'Create group'}
          </Button>
        </div>
      </fieldset>
    </form>
  {/snippet}
</FormDialog>

<style>
  .drawer-sections {
    display: flex;
    flex-direction: column;
    gap: 1.25rem;
  }

  .drawer-section {
    display: flex;
    flex-direction: column;
    gap: 0.9rem;
  }

  .drawer-section + .drawer-section {
    border-top: 1px solid var(--border);
    padding-top: 1.25rem;
  }

  .drawer-section-title {
    margin: 0;
    font-size: 0.75rem;
    font-weight: 600;
    letter-spacing: 0.05em;
    text-transform: uppercase;
    color: var(--foreground-muted);
  }

  .readonly-label {
    font-size: 0.85rem;
    font-weight: 500;
    color: var(--foreground);
  }

  .readonly-box {
    padding: 0.5rem 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle, var(--surface));
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }

  .cost-grid,
  .rate-grid {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 0.75rem;
  }

  .policy-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 0.75rem;
  }

  .form-actions {
    justify-content: flex-end;
  }

  @media (max-width: 34rem) {
    .cost-grid,
    .rate-grid,
    .policy-grid {
      grid-template-columns: 1fr;
    }
  }
</style>
