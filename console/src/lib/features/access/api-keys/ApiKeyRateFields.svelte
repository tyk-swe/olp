<script lang="ts">
  import FormField from '#lib/components/FormField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { type listBudgetGroups } from '#lib/domain/budget-groups/api.js';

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
</script>

<div class="form-grid limits">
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
  <InputField
    label="Daily cost budget (optional)"
    error={errors.dailyCostLimit}
    inputmode="decimal"
    placeholder="10.00"
    bind:value={form.dailyCostLimit}
    disabled={!canManage}
  />
  <InputField
    label="Weekly cost budget (optional)"
    error={errors.weeklyCostLimit}
    inputmode="decimal"
    placeholder="100.00"
    bind:value={form.weeklyCostLimit}
    disabled={!canManage}
  />
</div>
<div class="form-grid custom-budget-inputs">
  <InputField
    label="Total / lifetime cost budget (optional)"
    error={errors.totalCostLimit}
    inputmode="decimal"
    placeholder="500.00"
    hint="Non-resetting lifetime cap unless a budget duration is set."
    bind:value={form.totalCostLimit}
    disabled={!canManage}
  />
  <InputField
    label="Budget duration (optional)"
    error={errors.budgetDuration}
    placeholder="1h, 10d, 30d"
    hint="Custom rolling window for the total budget (units m, h, d, w)."
    bind:value={form.budgetDuration}
    disabled={!canManage}
  />
</div>
<RunLimits
  prefix="key-run"
  value={form.runLimits}
  disabled={!canManage}
  onChange={(value) => (form.runLimits = value)}
/>

<style>
  .limits,
  .budget-inputs {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }

  .custom-budget-inputs {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }

  @media (max-width: 40rem) {
    .limits,
    .budget-inputs,
    .custom-budget-inputs {
      grid-template-columns: 1fr;
    }
  }
</style>
