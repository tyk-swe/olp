<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { type listBudgetGroups } from '#lib/domain/budget-groups/api.js';
  import { enforcementModeLabels } from '#lib/features/budgets/limitForm.js';

  import RunLimits from '#lib/features/budgets/RunLimits.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import type { PolicyField, ApiKeyFormState } from './apiKeyPolicy.js';
  import { ADMISSION_PRIORITIES } from '#lib/management/enums.js';

  let {
    form = $bindable(),
    errors,
    canManage,
    groups,
    matchingGroups
  }: {
    form: ApiKeyFormState;
    errors: FieldErrors<PolicyField>;
    canManage: boolean;
    groups: { isPending: boolean; data?: Awaited<ReturnType<typeof listBudgetGroups>> };
    matchingGroups: Awaited<ReturnType<typeof listBudgetGroups>>;
  } = $props();

  const hasTotalBudget = $derived(Boolean(form.totalCostLimit.trim()));
  const additionalLimitCount = $derived(
    [
      form.tokensPerMinute,
      form.maxConcurrency,
      form.dailyCostLimit,
      form.weeklyCostLimit,
      form.totalCostLimit,
      form.budgetDuration,
      form.budgetGroupId,
      form.priority,
      form.maxPriority
    ].filter((value) => value.trim() !== '').length
  );
  const runLimitsCount = $derived(
    form.runLimits
      ? Object.values(form.runLimits).filter(
          (value) => value !== undefined && value !== null && String(value).trim() !== ''
        ).length
      : 0
  );
</script>

<div class="form-grid limits">
  <InputField
    label="Requests per minute"
    type="number"
    min="1"
    inputmode="numeric"
    value={form.requestsPerMinute}
    oninput={(event) => (form.requestsPerMinute = event.currentTarget.value)}
    disabled={!canManage}
    error={errors.requestsPerMinute}
  />
  <InputField
    label="Monthly cost budget"
    error={errors.monthlyCostLimit}
    inputmode="decimal"
    placeholder="100.00"
    bind:value={form.monthlyCostLimit}
    disabled={!canManage}
  />
  <SelectField
    label="Enforcement mode"
    error={errors.enforcementMode}
    hint={form.enforcementMode === 'soft'
      ? 'Requests proceed past the limit; spend still accrues and alerts fire.'
      : 'Requests are rejected with HTTP 429 once the limit is reached.'}
    options={enforcementModeLabels}
    bind:value={form.enforcementMode}
    disabled={!canManage}
  />
</div>
<p class="section-help">Leave blank for no limit. Budgets use the installation currency and time zone.</p>

<Advanced label="Additional rate & budget limits" defer={false}>
  {#snippet badge()}
    {#if additionalLimitCount > 0}
      <StatusBadge label={`${additionalLimitCount} configured`} />
    {/if}
  {/snippet}
  <div class="form-grid secondary-rates">
    <InputField
      label="Tokens per minute"
      type="number"
      min="1"
      inputmode="numeric"
      value={form.tokensPerMinute}
      oninput={(event) => (form.tokensPerMinute = event.currentTarget.value)}
      disabled={!canManage}
      error={errors.tokensPerMinute}
    />
    <InputField
      label="Concurrent requests"
      type="number"
      min="1"
      inputmode="numeric"
      value={form.maxConcurrency}
      oninput={(event) => (form.maxConcurrency = event.currentTarget.value)}
      disabled={!canManage}
      error={errors.maxConcurrency}
    />
  </div>
  <div class="form-grid recurring-budgets">
    <InputField
      label="Daily cost budget"
      error={errors.dailyCostLimit}
      inputmode="decimal"
      placeholder="10.00"
      bind:value={form.dailyCostLimit}
      disabled={!canManage}
    />
    <InputField
      label="Weekly cost budget"
      error={errors.weeklyCostLimit}
      inputmode="decimal"
      placeholder="100.00"
      bind:value={form.weeklyCostLimit}
      disabled={!canManage}
    />
  </div>
  <div class="form-grid custom-budget-inputs">
    <InputField
      label="Total / lifetime cost budget"
      error={errors.totalCostLimit}
      inputmode="decimal"
      placeholder="500.00"
      hint="Non-resetting lifetime cap unless a budget duration is set."
      value={form.totalCostLimit}
      oninput={(event) => {
        form.totalCostLimit = event.currentTarget.value;
        if (!form.totalCostLimit.trim()) form.budgetDuration = '';
      }}
      disabled={!canManage}
    />
    <InputField
      label="Budget duration"
      error={errors.budgetDuration}
      placeholder="1h, 10d, 30d"
      hint={hasTotalBudget
        ? 'Custom rolling window for the total budget (units m, h, d, w).'
        : 'Set a total budget to enable custom duration.'}
      bind:value={form.budgetDuration}
      disabled={!canManage || !hasTotalBudget}
    />
  </div>
  <div class="form-grid budget-inputs">
    {#if groups.isPending}
      <FormField id="budget-group" label="Shared budget group (optional)" hasControl={false}>
        {#snippet control()}
          <Skeleton label="Loading groups…" rows={1} />
        {/snippet}
      </FormField>
    {:else}
      <SelectField
        id="budget-group"
        label="Shared budget group (optional)"
        placeholder="No shared group"
        bind:value={form.budgetGroupId}
        disabled={!canManage}
        options={matchingGroups.map((group) => ({ value: group.id, label: group.name }))}
      />
    {/if}
    <SelectField
      label="Admission priority"
      bind:value={form.priority}
      disabled={!canManage}
      hint="Queue class under saturation."
      error={errors.priority}
      placeholder="Normal"
      options={ADMISSION_PRIORITIES.map((value) => ({ value, label: value }))}
    />
    <SelectField
      label="Highest requestable priority"
      bind:value={form.maxPriority}
      error={errors.maxPriority}
      disabled={!canManage}
      hint="Max class allowed via X-OLP-Routing."
      placeholder="Its default"
      options={ADMISSION_PRIORITIES.map((value) => ({ value, label: value }))}
    />
  </div>
</Advanced>

<Advanced label="Workflow run limits" defer={false}>
  {#snippet badge()}
    {#if runLimitsCount > 0}
      <StatusBadge label={`${runLimitsCount} configured`} />
    {/if}
  {/snippet}
  <RunLimits
    prefix="key-run"
    value={form.runLimits}
    disabled={!canManage}
    onChange={(value) => (form.runLimits = value)}
  />
</Advanced>

<style>
  .limits,
  .budget-inputs {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }

  .secondary-rates,
  .recurring-budgets,
  .custom-budget-inputs {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }

  @media (max-width: 48rem) {
    .limits,
    .secondary-rates,
    .recurring-budgets,
    .custom-budget-inputs,
    .budget-inputs {
      grid-template-columns: 1fr;
    }
  }
</style>
