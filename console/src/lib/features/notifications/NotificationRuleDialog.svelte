<script lang="ts">
  import { untrack } from 'svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import { hasChanges } from '#lib/editing/unsavedChanges.js';
  import ProjectScopeField from '#lib/domain/projects/ProjectScopeField.svelte';
  import { ruleEvents, newRuleDraft } from './ruleDraft';
  import type { RuleDraft, RuleField } from './ruleDraft';
  import type { Destination } from './api';
  import { ruleSubjectLabels, ruleWindowLabels } from './presentation';

  type SubjectOption = { id: string; name: string };

  let {
    draft = $bindable(),
    busy,
    error,
    errors,
    installationWide,
    subjectOptions,
    destinationOptions,
    onClose,
    onSubmit
  }: {
    draft: RuleDraft;
    busy: boolean;
    error: string;
    errors: FieldErrors<RuleField>;
    installationWide: boolean;
    subjectOptions: readonly SubjectOption[];
    destinationOptions: Destination[];
    onClose: () => void;
    onSubmit: (event: SubmitEvent & { currentTarget: HTMLFormElement }) => void;
  } = $props();

  const initial = untrack(() => $state.snapshot(draft));
  const dirty = $derived(hasChanges(initial, $state.snapshot(draft)));
  const ruleEvent = $derived(draft.event);
  const watchesBudget = $derived(ruleEvent === 'budget.threshold');
  const watchesKey = $derived(ruleEvent === 'key.expiring');
  const genericRule = $derived(!watchesBudget && ruleEvent !== 'provider.grant.lapsed');
  const installationBudgetSubject = $derived(
    draft.event === 'budget.threshold' && (draft.subjectKind === 'installation' || draft.subjectKind === 'organization')
  );
  const ruleProjectScoped = $derived(ruleEvents[ruleEvent].scope === 'project' && !installationBudgetSubject);
  const subjectKindOptions = $derived(
    Object.entries(ruleSubjectLabels).map(([value, label]) => ({
      value,
      label,
      disabled: !installationWide && (value === 'installation' || value === 'organization')
    }))
  );
  const eventHelp = $derived(
    watchesBudget
      ? "Sends when a subject's accrued spend crosses the threshold within the window."
      : watchesKey
        ? 'Sends once when the key expires or reaches its rotation date within the lead time.'
        : ruleEvent === 'spend.spike'
          ? 'Sends once when a complete UTC day of project spend jumps above its recent baseline by both thresholds.'
          : ruleEvent === 'report.spend'
            ? 'Reports spending for the last complete UTC day, week, or month based on the selected period.'
            : genericRule
              ? 'Sends metadata only when the signal triggers and recovers. Cooldown repeats share one incident key.'
              : 'A grant lapses when its provider plugin can no longer refresh it.'
  );
  const eventOptions = $derived(
    Object.values(ruleEvents).map((definition) => ({
      value: definition.event,
      label: definition.label,
      disabled: !installationWide && definition.scope !== 'project'
    }))
  );
</script>

<FormDialog title="New alert rule" placement="side" requiredLegend {dirty} {busy} {onClose}>
  {#snippet children(close)}
    <form onsubmit={onSubmit}>
      <fieldset disabled={busy}>
        <div class="form-grid">
          <InputField label="Rule name" error={errors.name} bind:value={draft.name} required />
          <SelectField
            label="Event"
            value={ruleEvent}
            options={eventOptions}
            hint={eventHelp}
            onchange={(event) => {
              const selected = Object.values(ruleEvents).find(
                (definition) => definition.event === event.currentTarget.value
              );
              if (selected) draft = newRuleDraft(selected.event, draft);
            }}
          />
          {#if ruleProjectScoped}
            <ProjectScopeField
              id="rule-project"
              bind:value={draft.projectId}
              unassigned={installationWide && draft.event !== 'spend.spike'}
            />
          {/if}
          {#if draft.event === 'budget.threshold' || draft.event === 'key.expiring'}
            {@const watched = draft}
            <SelectField
              label="Subject"
              options={watchesKey ? { api_key: ruleSubjectLabels.api_key } : subjectKindOptions}
              disabled={watchesKey}
              bind:value={draft.subjectKind}
            />
            <SelectField
              label={ruleSubjectLabels[draft.subjectKind]}
              error={errors.subjectId}
              options={[
                { value: '', label: 'Choose a subject', disabled: true },
                ...subjectOptions.map((subject) => ({ value: subject.id, label: subject.name }))
              ]}
              required
              bind:value={watched.subjectId}
            />
            {#if draft.event === 'budget.threshold'}
              {@const budget = draft}
              <SelectField label="Window" options={ruleWindowLabels} bind:value={draft.window} />
              <InputField
                label="Threshold %"
                error={errors.threshold}
                inputmode="numeric"
                bind:value={budget.threshold}
                required
              />
            {/if}
          {/if}
          {#each ruleEvents[ruleEvent].fields as field (field.key)}
            <FormField label={field.label} error={errors[field.key]}>
              {#snippet control(attributes)}
                <input
                  {...attributes}
                  inputmode={field.inputmode}
                  value={draft.values[field.key] ?? ''}
                  oninput={(e) => (draft.values = { ...draft.values, [field.key]: e.currentTarget.value })}
                  placeholder="Default"
                />
              {/snippet}
            </FormField>
          {/each}
          {#if draft.event === 'route.latency'}
            <SelectField
              label="Metric"
              options={[
                { value: 'ttft', label: 'Time to first token' },
                { value: 'latency', label: 'Total latency' }
              ]}
              bind:value={draft.metric}
            />
          {/if}
          {#if draft.event === 'report.spend'}
            <SelectField
              label="Period"
              options={[
                { value: 'daily', label: 'Daily' },
                { value: 'weekly', label: 'Weekly' },
                { value: 'monthly', label: 'Monthly' }
              ]}
              bind:value={draft.period}
            />
          {/if}
          <SelectField
            label="Destination"
            error={errors.destinationId}
            options={[
              { value: '', label: 'Choose a destination', disabled: true },
              ...destinationOptions.map((destination) => ({ value: destination.id, label: destination.name }))
            ]}
            required
            bind:value={draft.destinationId}
          />
        </div>
      </fieldset>
      <FormErrorSummary message={error} />
      <FormActions
        sticky
        submit="Create rule"
        busyLabel="Creating…"
        {busy}
        disabled={!draft.name.trim() || ('subjectId' in draft && !draft.subjectId) || !draft.destinationId}
        onCancel={close}
      />
    </form>
  {/snippet}
</FormDialog>
