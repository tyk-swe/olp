<script lang="ts">
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import type { components } from '#lib/management/schema.js';

  type Report = Pick<
    components['schemas']['ApiKeyBudgetResponse'],
    'enforcement_mode' | 'enforcement_state' | 'applied_throttle_percent' | 'enforcement_active'
  >;

  let {
    report,
    configuredMode,
    enabled = true
  }: { report: Report; configuredMode?: Report['enforcement_mode']; enabled?: boolean } = $props();
  const mode = $derived(report.enforcement_mode ?? configuredMode);
  const state = $derived(report.enforcement_state);
</script>

{#if !enabled || report.enforcement_active === false}
  <StatusBadge label="Saved policy · not enforced" />
{:else if state === 'throttled'}
  <StatusBadge
    tone="warning"
    label={report.applied_throttle_percent == null ? 'Throttled' : `Throttled · ${report.applied_throttle_percent}%`}
  />
{:else if state === 'soft_exceeded'}
  <StatusBadge tone="warning" label="Soft cap exceeded" />
{:else if state === 'exhausted'}
  <StatusBadge tone="danger" label="Budget exhausted" />
{:else if mode === 'throttle'}
  <StatusBadge label={state === 'normal' ? 'Throttle configured · normal rates' : 'Throttle configured'} />
{:else if mode === 'soft'}
  <StatusBadge label="Soft cap" />
{:else if state === 'normal'}
  <StatusBadge label={mode === 'hard' ? 'Hard cap · within budget' : 'Within budget'} />
{:else if mode === 'hard'}
  <StatusBadge label="Hard cap" />
{/if}
