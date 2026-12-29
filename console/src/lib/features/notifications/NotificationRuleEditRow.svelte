<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { ruleEvents } from './ruleDraft';
  import type { Destination, Rule } from './api';
  import type { RuleConfigurationDraft, RuleField } from './ruleDraft';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import { budgetThresholdLabel, subjectLabel, windowLabel } from './presentation';

  let {
    rule,
    name = $bindable(''),
    destinationId = $bindable(''),
    configuration = $bindable(),
    destinations,
    busy,
    errors,
    onSave,
    onCancel
  }: {
    rule: Rule;
    name: string;
    destinationId: string;
    configuration: RuleConfigurationDraft;
    destinations: Destination[];
    busy: boolean;
    errors: FieldErrors<RuleField>;
    onSave: () => void;
    onCancel: () => void;
  } = $props();

  const destinationOptions = $derived([
    { value: '', label: 'In-app only (none)' },
    ...destinations
      .filter((d) => (d.project_id ?? null) === (rule.project_id ?? null))
      .map((destination) => ({ value: destination.id, label: destination.name }))
  ]);
</script>

<td>
  <InputField compact label="Rule name" error={errors.name} bind:value={name} disabled={busy} required /><small>
    {rule.project_name ?? 'Installation-wide'}
  </small>
</td><td>{ruleEvents[rule.event].label}</td><td>
  {subjectLabel(rule)}
</td><td>{windowLabel(rule.window_kind)}</td><td>
  <div class="form-grid rule-fields">
    {budgetThresholdLabel(rule) ?? ''}
    {#each ruleEvents[rule.event].fields as field (field.key)}
      <InputField
        compact
        label={field.label}
        error={errors[field.key]}
        inputmode={field.inputmode}
        disabled={busy}
        placeholder="Default"
        bind:value={
          () => configuration.values[field.key] ?? '',
          (next) => (configuration.values = { ...configuration.values, [field.key]: next })
        }
      />
    {/each}
    {#if configuration.event === 'route.latency'}
      <SelectField
        compact
        label="Metric"
        bind:value={configuration.metric}
        disabled={busy}
        options={[
          { value: 'ttft', label: 'Time to first token' },
          { value: 'latency', label: 'Total latency' }
        ]}
      />
    {/if}
    {#if configuration.event === 'report.spend'}
      <SelectField
        compact
        label="Period"
        bind:value={configuration.period}
        disabled={busy}
        options={[
          { value: 'daily', label: 'Daily' },
          { value: 'weekly', label: 'Weekly' },
          { value: 'monthly', label: 'Monthly' }
        ]}
      />
    {/if}
  </div>
</td><td>
  <SelectField
    compact
    label="Destination"
    error={errors.destinationId}
    bind:value={destinationId}
    disabled={busy}
    options={destinationOptions}
  />
</td><td>{rule.enabled ? 'Yes' : 'No'}</td><td>
  <div class="row-actions">
    <Button variant="primary" small {busy} onclick={() => onSave()}>
      {busy ? 'Saving…' : 'Save'}
    </Button><Button variant="quiet" small disabled={busy} onclick={onCancel}>Cancel</Button>
  </div>
</td>
