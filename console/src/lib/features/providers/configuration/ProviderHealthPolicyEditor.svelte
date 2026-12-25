<script lang="ts" generics="Values extends ProviderEditValues">
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import type { ProviderEditValues } from '#lib/features/providers/providerEditor.js';
  import type { ConnectionField } from '#lib/features/providers/wizard/connectionValidation.js';
  import { listSettings, settingsKeys } from '#lib/features/settings/api.js';
  import { HEALTH_SETTINGS, type HealthSettingSpec } from '#lib/features/settings/validation.js';
  import { NativeNumber, nativeObject, type NativeObject, type NativeValue } from '#lib/nativeJson.js';
  import { useRole } from '#lib/session/useRole.svelte.js';

  let {
    values,
    idPrefix = 'detail',
    errors = {},
    disabled = false,
    onChange
  }: {
    values: Values;
    idPrefix?: string;
    errors?: FieldErrors<ConnectionField>;
    disabled?: boolean;
    onChange?: () => void;
  } = $props();

  const ERROR_FIELD: Record<HealthSettingSpec['policyField'], ConnectionField> = {
    failure_threshold: 'healthFailureThreshold',
    failure_window_seconds: 'healthFailureWindowSeconds',
    circuit_open_seconds: 'healthCircuitOpenSeconds',
    rate_limit_cooldown_seconds: 'healthRateLimitCooldownSeconds',
    max_cooldown_seconds: 'healthMaxCooldownSeconds',
    credential_cooldown_seconds: 'healthCredentialCooldownSeconds'
  };

  const access = useRole();
  const canReadSettings = $derived(access.allows('GET /api/v1/settings'));
  const settings = createQuery(() => ({
    queryKey: settingsKeys.all(),
    queryFn: ({ signal }) => listSettings(signal),
    enabled: canReadSettings,
    notifyOnChangeProps: 'all'
  }));

  const fieldsDisabled = $derived(disabled || !values.document.fieldsAvailable);
  const policyObject = $derived.by(() => {
    const raw = values.document.at(['options', 'health_policy']);
    return nativeObject(raw) ? raw : undefined;
  });
  const hasOverrides = $derived(
    HEALTH_SETTINGS.some((spec) => {
      const value = policyObject?.[spec.policyField];
      return value !== undefined && value !== null && value !== '';
    })
  );

  function inheritedDefault(spec: HealthSettingSpec): number {
    const raw = settings.data?.find((item) => item.key === spec.key)?.value;
    if (raw && /^\d+$/.test(raw.trim())) {
      return Number.parseInt(raw.trim(), 10);
    }
    return spec.defaultValue;
  }

  function currentValue(spec: HealthSettingSpec): string {
    const value = policyObject?.[spec.policyField];
    if (value instanceof NativeNumber) return value.source;
    if (typeof value === 'number') return String(value);
    if (typeof value === 'string') return value;
    return '';
  }

  function updateField(spec: HealthSettingSpec, raw: string) {
    const next: Record<string, NativeValue> = policyObject ? { ...policyObject } : {};
    const trimmed = raw.trim();
    if (!trimmed) {
      delete next[spec.policyField];
    } else if (/^-?\d+$/.test(trimmed)) {
      next[spec.policyField] = Number.parseInt(trimmed, 10);
    } else {
      next[spec.policyField] = trimmed;
    }
    const remainingKeys = Object.keys(next).filter((key) => next[key] !== undefined && next[key] !== null);
    values.document.set(['options', 'health_policy'], remainingKeys.length ? (next as NativeObject) : undefined);
    onChange?.();
  }

  function resetAll() {
    values.document.set(['options', 'health_policy'], undefined);
    onChange?.();
  }
</script>

<section class="health-policy" aria-labelledby={`${idPrefix}-health-policy-heading`}>
  <div class="header">
    <div>
      <h3 id={`${idPrefix}-health-policy-heading`}>Circuit breaker &amp; cooldown overrides</h3>
      <p class="subtitle">
        Leave any field blank to inherit the installation default. Set a value to override failover sensitivity for this
        provider only.
      </p>
    </div>
    {#if hasOverrides}
      <Button small disabled={fieldsDisabled} onclick={resetAll}>Reset to defaults</Button>
    {/if}
  </div>

  <div class="form-grid">
    {#each HEALTH_SETTINGS as spec (spec.key)}
      {@const inherited = inheritedDefault(spec)}
      {@const value = currentValue(spec)}
      {@const overridden = value !== ''}
      <InputField
        id={`${idPrefix}-health-${spec.policyField}`}
        label={`${spec.shortLabel} (${spec.unit})`}
        type="number"
        inputmode="numeric"
        min={spec.min}
        max={spec.max}
        step="1"
        {value}
        placeholder={`Default: ${inherited} ${spec.unit}`}
        hint={overridden
          ? `Overridden (default: ${inherited} ${spec.unit}). Range ${spec.min}–${spec.max}. Clear to inherit.`
          : `Inherits installation default: ${inherited} ${spec.unit}. Range ${spec.min}–${spec.max}.`}
        error={errors[ERROR_FIELD[spec.policyField]]}
        disabled={fieldsDisabled}
        oninput={(event) => updateField(spec, event.currentTarget.value)}
      />
    {/each}
  </div>
</section>

<style>
  .health-policy {
    display: grid;
    gap: var(--space);
    padding-top: var(--space);
    border-top: 1px solid var(--border-hairline);
  }

  .header {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-start;
    justify-content: space-between;
    gap: var(--space-tight) var(--space);
  }

  h3 {
    font-size: var(--text-body);
    font-weight: 600;
    color: var(--foreground);
  }

  .subtitle {
    margin-top: 0.25rem;
    color: var(--foreground-subtle);
    font-size: var(--text-body-sm);
  }
</style>
