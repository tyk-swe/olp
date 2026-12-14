<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import RuleSilenceEditor from './RuleSilenceEditor.svelte';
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
    editingRule,
    onSave,
    onCancel,
    onSilenceSaved
  }: {
    rule: Rule;
    name: string;
    destinationId: string;
    configuration: RuleConfigurationDraft;
    destinations: Destination[];
    busy: boolean;
    errors: FieldErrors<RuleField>;
    editingRule: Rule | null;
    onSave: () => void;
    onCancel: () => void;
    onSilenceSaved: (value: Rule) => Promise<void>;
  } = $props();

  const id = $props.id();
  function reported(field: RuleField) {
    return errors[field] ? { 'aria-invalid': 'true' as const, 'aria-describedby': `${id}-${field}` } : {};
  }
</script>

{#snippet problemAt(field: RuleField)}
  {#if errors[field]}<p class="field-error" id="{id}-{field}">
      {errors[field]}
    </p>{/if}
{/snippet}

<tr>
  <td>
    <input {...reported('name')} aria-label="Rule name" bind:value={name} disabled={busy} required />{@render problemAt(
      'name'
    )}<small>
      {rule.project_name ?? 'Installation-wide'}
    </small>
  </td><td>{ruleEvents[rule.event].label}</td><td>
    {subjectLabel(rule)}
  </td><td>{windowLabel(rule.window_kind)}</td><td>
    <div class="form-grid">
      {budgetThresholdLabel(rule) ?? ''}
      {#each ruleEvents[rule.event].fields as field (field.key)}
        <label class="form-field">
          <small>{field.label}</small>
          <input
            {...reported(field.key)}
            aria-label={field.label}
            inputmode={field.inputmode}
            value={configuration.values[field.key] ?? ''}
            disabled={busy}
            oninput={(e) => (configuration.values = { ...configuration.values, [field.key]: e.currentTarget.value })}
            placeholder="Default"
          />
        </label>
      {/each}
      {#if configuration.event === 'route.latency'}<select
          aria-label="Metric"
          bind:value={configuration.metric}
          disabled={busy}
        >
          <option value="ttft">Time to first token</option><option value="latency"> Total latency </option>
        </select>{/if}
      {#if configuration.event === 'report.spend'}<select
          aria-label="Period"
          bind:value={configuration.period}
          disabled={busy}
        >
          <option value="daily">Daily</option><option value="weekly"> Weekly </option><option value="monthly">
            Monthly
          </option>
        </select>{/if}
    </div>
    {#each ruleEvents[rule.event].fields as field (field.key)}
      {@render problemAt(field.key)}
    {/each}
  </td><td>
    <select {...reported('destinationId')} aria-label="Destination" bind:value={destinationId} disabled={busy}>
      {#each destinations.filter((d) => (d.project_id ?? null) === (rule.project_id ?? null)) as destination (destination.id)}<option
          value={destination.id}
        >
          {destination.name}
        </option>{/each}
    </select>{@render problemAt('destinationId')}
  </td><td>{rule.enabled ? 'Yes' : 'No'}</td><td>
    <div class="row-actions">
      <Button variant="primary" small disabled={busy} aria-busy={busy} onclick={() => onSave()}>
        {busy ? 'Saving…' : 'Save'}
      </Button><Button variant="quiet" small disabled={busy} onclick={onCancel}>Cancel</Button>
    </div>
  </td>
</tr>
{#if editingRule?.event === 'route.latency' && editingRule.project_id && destinations.some((destination) => destination.id === editingRule?.destination_id && destination.type === 'webhook')}
  {@const destinationChanged = destinationId !== editingRule.destination_id}
  <tr>
    <td colspan="8">
      {#if destinationChanged}
        <small>Save or undo the destination change before editing the silence.</small>
      {/if}
      <RuleSilenceEditor rule={editingRule} disabled={busy || destinationChanged} saved={onSilenceSaved} />
    </td>
  </tr>
{/if}

<style>
  td > small {
    display: block;
    color: var(--foreground-muted);
  }
</style>
