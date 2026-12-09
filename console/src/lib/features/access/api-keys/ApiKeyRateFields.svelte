<script lang="ts">
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import RunLimits from '#lib/features/budgets/RunLimits.svelte';
  import type { ApiKeyFormState } from './apiKeyPolicy.js';
  import type { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import { ADMISSION_PRIORITIES } from '#lib/management/enums.js';

  let {
    form = $bindable(),
    errors,
    canManage,
    services
  }: {
    form: ApiKeyFormState;
    errors: Record<string, string>;
    canManage: boolean;
    services: ReturnType<typeof useServiceCapabilities>;
  } = $props();
</script>

<section aria-labelledby="limits-heading">
  <h2 id="limits-heading">Rate limits</h2>
  <p class="section-help">
    {services.limitsEnforced
      ? 'Leave a field blank for no limit.'
      : 'These values are saved for future enforcement. They do not restrict requests yet. Leave blank for no limit.'}
  </p>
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
  <Advanced label="Priority and agent run limits" open={Boolean(errors.priority)}>
    <div class="advanced-fields">
      <div class="form-grid limits">
        <SelectField
          label="Admission priority"
          bind:value={form.priority}
          disabled={!canManage}
          hint="The class a saturated gateway queues this key's requests in."
          error={errors.priority}
          placeholder="Normal"
          options={ADMISSION_PRIORITIES.map((value) => ({ value, label: value }))}
        />
        <SelectField
          label="Highest requestable priority"
          bind:value={form.maxPriority}
          disabled={!canManage}
          hint="Callers may ask for up to this class in the X-OLP-Routing header."
          placeholder="Its default"
          options={ADMISSION_PRIORITIES.map((value) => ({ value, label: value }))}
        />
      </div>
      <RunLimits
        prefix="key-run"
        value={form.runLimits}
        disabled={!canManage}
        onChange={(value) => (form.runLimits = value)}
      />
    </div>
  </Advanced>
</section>

<style>
  .advanced-fields {
    display: grid;
    gap: 1.25rem;
  }

  .limits {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }

  @media (max-width: 40rem) {
    .limits {
      grid-template-columns: 1fr;
    }
  }
</style>
