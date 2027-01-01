<script lang="ts" generics="Form extends RotationForm">
  import CheckField from '#lib/components/CheckField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import type { RotationForm } from './apiKeyPolicy.js';

  let {
    form = $bindable(),
    intervalError,
    overlapError,
    disabled = false,
    maxIntervalDays,
    onToggle
  }: {
    form: Form;
    intervalError?: string;
    overlapError?: string;
    disabled?: boolean;
    maxIntervalDays?: number | null;
    onToggle?: () => void;
  } = $props();
</script>

<InputField
  label="Rotation reminder interval (days)"
  full
  inputmode="numeric"
  bind:value={form.rotationIntervalDays}
  error={intervalError}
  placeholder="No scheduled reminder"
  {disabled}
  hint={`${maxIntervalDays ? `1–${maxIntervalDays} days (organization maximum).` : '1–3650 days.'} Required when automatic rotation is enabled.`}
/>
<fieldset class="checks">
  <legend>Automatic rotation</legend>
  <CheckField
    bind:checked={form.autoRotate}
    {disabled}
    onchange={() => onToggle?.()}
    label="Automatically rotate key when due"
  />
  <p class="section-help">
    When enabled, OLP rotates the key automatically on schedule, keeps the previous secret valid during the overlap
    window, and seals the new secret for one-time claim.
  </p>
</fieldset>
{#if form.autoRotate}
  <InputField
    label="Auto-rotation overlap (seconds)"
    full
    inputmode="numeric"
    bind:value={form.autoRotateOverlapSeconds}
    error={overlapError}
    placeholder="86400"
    {disabled}
    hint="60–86400 seconds (defaults to 86400 / 24 hours)."
  />
{/if}

<style>
  .checks {
    display: flex;
    flex-wrap: wrap;
    gap: 0.25rem 1.25rem;
  }

  .checks legend {
    width: 100%;
    margin-bottom: 0.5rem;
    font-weight: 500;
  }

  .checks :global(label) {
    min-height: var(--control-height);
  }
</style>
