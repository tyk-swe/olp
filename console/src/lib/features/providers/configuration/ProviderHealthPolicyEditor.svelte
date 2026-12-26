<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import { handoffFocusOnUnmount } from '#lib/a11y/focusHandoff.js';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import { listSettings, settingsKeys } from '#lib/features/settings/api.js';
  import { HEALTH_SETTINGS, type HealthSettingSpec } from '#lib/features/settings/validation.js';
  import { nativeEntries, nativeObject } from '#lib/nativeJson.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import type { ConfigurationDraft } from './configurationDraft.svelte';
  import type { ConnectionField } from '../wizard/connectionValidation';

  let {
    draft,
    idPrefix,
    disabled = false,
    errors = {},
    onChange
  }: {
    draft: ConfigurationDraft;
    idPrefix: string;
    disabled?: boolean;
    errors?: FieldErrors<ConnectionField>;
    onChange: () => void;
  } = $props();

  const FIELD_ERROR_KEYS: Record<HealthSettingSpec['field'], ConnectionField> = {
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

  const inheritedDefaults = $derived.by(() => {
    const byKey: Record<string, number> = {};
    for (const spec of HEALTH_SETTINGS) {
      byKey[spec.key] = spec.defaultValue;
    }
    for (const item of settings.data ?? []) {
      if (item.key in byKey) {
        const parsed = Number.parseInt(item.value, 10);
        if (Number.isInteger(parsed) && parsed > 0) {
          byKey[item.key] = parsed;
        }
      }
    }
    return byKey;
  });

  const policyObject = $derived.by(() => {
    const raw = draft.at(['options', 'health_policy']);
    return nativeObject(raw) ? raw : undefined;
  });

  const hasOverrides = $derived(
    policyObject !== undefined && nativeEntries(policyObject).some(([, value]) => value !== null && value !== undefined)
  );

  function overrideText(field: HealthSettingSpec['field']): string {
    const value = draft.at(['options', 'health_policy', field]);
    return typeof value === 'number' ? String(value) : '';
  }

  function clientError(spec: HealthSettingSpec): string | undefined {
    const value = draft.at(['options', 'health_policy', spec.field]);
    if (value === undefined || value === null) return undefined;
    if (typeof value !== 'number' || !Number.isInteger(value) || value < spec.min || value > spec.max) {
      const unitSuffix = spec.unit === 'seconds' ? ' seconds' : '';
      return `Use an integer from ${spec.min} to ${spec.max}${unitSuffix}.`;
    }
    return undefined;
  }

  function updateField(spec: HealthSettingSpec, raw: string) {
    const trimmed = raw.trim();
    if (!trimmed) {
      draft.set(['options', 'health_policy', spec.field], undefined);
      const remaining = draft.at(['options', 'health_policy']);
      if (nativeObject(remaining) && nativeEntries(remaining).every(([, v]) => v === null || v === undefined)) {
        draft.set(['options', 'health_policy'], undefined);
      }
      onChange();
      return;
    }
    const parsed = Number(trimmed);
    draft.set(['options', 'health_policy', spec.field], Number.isFinite(parsed) ? parsed : trimmed);
    onChange();
  }

  let containerEl = $state<HTMLDivElement>();

  function resetAll() {
    draft.set(['options', 'health_policy'], undefined);
    onChange();
  }
</script>

<div class="health-policy stack" bind:this={containerEl}>
  <p class="intro">
    Leave any field blank to inherit the installation default. Set a value to override circuit-breaker or cooldown
    behavior for this provider connection.
  </p>
  <div class="form-grid">
    {#each HEALTH_SETTINGS as spec (spec.field)}
      {@const inherited = inheritedDefaults[spec.key]}
      {@const currentValue = overrideText(spec.field)}
      {@const overridden = currentValue !== ''}
      {@const error = errors[FIELD_ERROR_KEYS[spec.field]] ?? clientError(spec)}
      {@const hint = overridden
        ? `Overrides installation default (${inherited} ${spec.unit}). Range: ${spec.min}–${spec.max} ${spec.unit}.`
        : `Inherits installation default (${inherited} ${spec.unit}). Range: ${spec.min}–${spec.max} ${spec.unit}.`}
      <FormField id={`${idPrefix}-health-${spec.field}`} label={spec.providerLabel} {hint} {error}>
        {#snippet control(attrs)}
          <span class="suffix">
            <input
              {...attrs}
              type="number"
              inputmode="numeric"
              min={spec.min}
              max={spec.max}
              step="1"
              placeholder={`${inherited} (default)`}
              value={currentValue}
              {disabled}
              oninput={(event) => updateField(spec, event.currentTarget.value)}
            />
            <span aria-hidden="true">{spec.unit}</span>
          </span>
        {/snippet}
      </FormField>
    {/each}
  </div>
  {#if hasOverrides}
    <div class="reset-action" use:handoffFocusOnUnmount={{ container: () => containerEl, target: 'input' }}>
      <Button {disabled} onclick={resetAll}>Reset to installation defaults</Button>
    </div>
  {/if}
</div>

<style>
  .intro {
    color: var(--foreground-subtle);
    font-size: var(--text-body-sm);
  }

  .suffix {
    display: flex;
    align-items: center;
    gap: var(--space-tight);
    color: var(--foreground-muted);
  }

  .suffix input {
    max-width: 10rem;
  }

  .reset-action,
  .health-policy :global(.button) {
    justify-self: start;
  }
</style>
