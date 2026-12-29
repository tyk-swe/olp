<script lang="ts" generics="Draft extends BehaviorForm">
  import Advanced from '#lib/components/Advanced.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import { enforcementModeLabels, type BehaviorField, type BehaviorForm } from './budgetBehavior.js';

  let {
    form = $bindable(),
    mode = $bindable(),
    errors = {},
    modeError,
    allowInheritedMode = false,
    disabled = false,
    onchange
  }: {
    form: Draft;
    mode: string;
    errors?: FieldErrors<BehaviorField>;
    modeError?: string;
    allowInheritedMode?: boolean;
    disabled?: boolean;
    onchange?: () => void;
  } = $props();
  const hint = $derived(
    mode === ''
      ? 'Use the tier’s enforcement mode when available. Otherwise, use a hard cap.'
      : mode === 'throttle'
        ? 'After the budget is spent, use a percentage of each base rate. Set a fallback for any rate without a base limit.'
        : mode === 'soft'
          ? 'Requests proceed past the limit. Spend still accrues and alerts fire.'
          : 'Requests are rejected with HTTP 429 once the limit is reached.'
  );
  const overspendErrorId = $props.id();
  let showRollover = $state(false);
  $effect(() => {
    // Keep the disclosure open while users clear a value or correct an error.
    if (
      form.rollover_overspend ||
      form.rollover_unused_cap.trim() ||
      errors.rollover_unused_cap ||
      errors.rollover_overspend
    ) {
      showRollover = true;
    }
  });
</script>

<SelectField
  label="Enforcement mode"
  {hint}
  placeholder={allowInheritedMode ? 'Use default' : undefined}
  options={enforcementModeLabels}
  error={modeError}
  bind:value={mode}
  {disabled}
  onchange={() => onchange?.()}
/>
{#if mode === 'throttle'}
  <InputField
    label="Rate after exhaustion (%)"
    inputmode="numeric"
    placeholder="1–99"
    hint="For example, 20 keeps 20% of normal request and token rates."
    required
    error={errors.throttle_percent}
    bind:value={form.throttle_percent}
    {disabled}
    oninput={() => onchange?.()}
  />
  <InputField
    label="Fallback requests per minute"
    inputmode="numeric"
    error={errors.throttle_requests_per_minute}
    bind:value={form.throttle_requests_per_minute}
    {disabled}
    oninput={() => onchange?.()}
  />
  <InputField
    label="Fallback tokens per minute"
    inputmode="numeric"
    error={errors.throttle_tokens_per_minute}
    bind:value={form.throttle_tokens_per_minute}
    {disabled}
    oninput={() => onchange?.()}
  />
{/if}
<div class="rollover">
  <Advanced label="Budget rollover" open={showRollover}>
    <p class="section-help">
      Applies to daily, weekly, monthly and custom periods. Lifetime budgets have no next period.
    </p>
    <CheckField
      label="Carry overspend into the next period"
      bind:checked={form.rollover_overspend}
      aria-invalid={errors.rollover_overspend ? 'true' : undefined}
      aria-describedby={errors.rollover_overspend ? overspendErrorId : undefined}
      {disabled}
      onchange={() => onchange?.()}
    />
    <FieldError id={overspendErrorId} message={errors.rollover_overspend} />
    <InputField
      label="Unused balance carryover cap"
      inputmode="decimal"
      placeholder="No carryover"
      hint="Maximum unspent amount to add to the next period’s budget, in the budget currency."
      error={errors.rollover_unused_cap}
      bind:value={form.rollover_unused_cap}
      {disabled}
      oninput={() => onchange?.()}
    />
  </Advanced>
</div>

<style>
  .rollover {
    grid-column: 1 / -1;
    min-width: 0;
  }
</style>
