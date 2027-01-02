<script lang="ts">
  import CheckField from '#lib/components/CheckField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { budgetGroupQueries } from '#lib/domain/budget-groups/api.js';
  import { createQuery } from '@tanstack/svelte-query';
  import type { SelfServiceKeysForm } from './selfServiceKeysPolicy';

  let {
    form = $bindable(),
    projectId,
    disabled = false
  }: { form: SelfServiceKeysForm; prefix?: string; projectId?: string; disabled?: boolean } = $props();

  const groups = createQuery(budgetGroupQueries.all);
  const groupOptions = $derived.by(() => {
    const options = (groups.data ?? [])
      .filter((group) => group.project_id === projectId)
      .map((group) => ({ value: group.id, label: group.name }));
    // A stored group that is no longer listed stays visible, so that it can be cleared.
    const stored = form.defaultBudgetGroupId;
    return !stored || options.some((option) => option.value === stored)
      ? options
      : [...options, { value: stored, label: stored }];
  });
</script>

<fieldset class="guardrails" {disabled}>
  <legend>Personal self-service API keys</legend>
  <p class="section-help">
    Allow project members (including viewers) to mint and manage personal API keys bounded by these guardrails.
  </p>
  <CheckField bind:checked={form.enabled} label="Enable personal self-service API keys" />

  {#if form.enabled}
    <div class="grid">
      <InputField
        label="Max daily cost limit"
        bind:value={form.dailyCostLimit}
        inputmode="decimal"
        placeholder="e.g. 10.00"
        hint="Hard ceiling per personal key per day (blank = uncapped)."
      />
      <InputField
        label="Default daily cost limit"
        bind:value={form.defaultDailyCostLimit}
        inputmode="decimal"
        placeholder="e.g. 5.00"
        hint="Applied when a member omits a daily limit."
      />
      <InputField
        label="Max weekly cost limit"
        bind:value={form.weeklyCostLimit}
        inputmode="decimal"
        placeholder="e.g. 50.00"
        hint="Hard ceiling per personal key per week."
      />
      <InputField
        label="Default weekly cost limit"
        bind:value={form.defaultWeeklyCostLimit}
        inputmode="decimal"
        placeholder="e.g. 25.00"
        hint="Applied when a member omits a weekly limit."
      />
      <InputField
        label="Max monthly cost limit"
        bind:value={form.monthlyCostLimit}
        inputmode="decimal"
        placeholder="e.g. 150.00"
        hint="Hard ceiling per personal key per month."
      />
      <InputField
        label="Default monthly cost limit"
        bind:value={form.defaultMonthlyCostLimit}
        inputmode="decimal"
        placeholder="e.g. 50.00"
        hint="Applied when a member omits a monthly limit."
      />
    </div>

    <div class="grid">
      <InputField
        label="Allowed routes"
        bind:value={form.allowedRoutes}
        placeholder="chat-fast, embed/*"
        hint="Comma-separated route slugs permitted for personal keys."
      />
      <InputField
        label="Allowed route groups"
        bind:value={form.allowedRouteGroups}
        placeholder="dev-models"
        hint="Comma-separated project route group names permitted for personal keys."
      />
    </div>

    <CheckField bind:checked={form.allowAllRoutes} label="Allow personal keys to enable access to all project routes" />

    <div class="grid">
      <InputField
        label="Max expiry (days)"
        bind:value={form.maxExpiryDays}
        inputmode="numeric"
        placeholder="e.g. 30"
        hint="Requires an expiration date within this many days (1–3650)."
      />
      <InputField
        label="Max active keys per user"
        bind:value={form.maxActiveKeysPerUser}
        inputmode="numeric"
        placeholder="e.g. 3"
        hint="Maximum non-revoked, non-expired personal keys per member (1–1000)."
      />
      <InputField
        label="Default limit template"
        bind:value={form.defaultLimitTemplate}
        placeholder="dev-tier"
        hint="Optional project limit template automatically attached to personal keys."
      />
      <SelectField
        label="Default budget group"
        placeholder="No budget group"
        options={groupOptions}
        bind:value={form.defaultBudgetGroupId}
        hint="Optional project budget group that new personal keys are charged to."
      />
    </div>
  {/if}
</fieldset>

<style>
  .guardrails {
    display: grid;
    gap: 1rem;
    margin: 0;
  }

  .grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(14rem, 1fr));
    gap: 0.75rem 1rem;
  }
</style>
