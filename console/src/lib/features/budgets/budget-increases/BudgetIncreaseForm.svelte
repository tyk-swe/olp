<script lang="ts">
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import type { EntitySource } from '#lib/components/entityOptions.js';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import type { IncreaseInput } from './api';
  import {
    budgetWindowLabels,
    type IncreaseDraft,
    type IncreaseField
  } from './increaseDraft';

  let {
    draft = $bindable(),
    errors,
    busy,
    submitted,
    canOrganize,
    canInstall,
    targetPicker,
    kinds,
    onSubmit,
    onReset,
    onCancel
  }: {
    draft: IncreaseDraft;
    errors: FieldErrors<IncreaseField>;
    busy: boolean;
    submitted: IncreaseInput | null;
    canOrganize: boolean;
    canInstall: boolean;
    targetPicker: { source: EntitySource; label: string } | null;
    kinds: { value: IncreaseInput['target']['kind']; label: string }[];
    onSubmit: (event: SubmitEvent & { currentTarget: HTMLFormElement }) => void;
    onReset: () => void;
    onCancel: () => void;
  } = $props();

  const targets = $derived<typeof kinds>([
    ...kinds,
    ...(canOrganize
      ? [{ value: 'organization' as const, label: 'Organization' }]
      : []),
    ...(canInstall
      ? [{ value: 'installation' as const, label: 'Installation' }]
      : [])
  ]);
</script>

<form onsubmit={onSubmit}>
  <fieldset disabled={busy || submitted !== null}>
    <div class="form-grid">
      <SelectField
        label="Budget boundary"
        error={errors.kind}
        bind:value={draft.kind}
      >
        {#each targets as option (option.value)}<option value={option.value}>
            {option.label}
          </option>{/each}
      </SelectField>
      {#if targetPicker}<FormField
          label={targetPicker.label}
          error={errors.resourceId}
        >
          {#snippet control(attributes)}
            {#key targetPicker.source}<EntityPicker
                {...attributes}
                source={targetPicker.source}
                bind:value={draft.resourceId}
                emptyLabel="Choose one"
                required
              />{/key}
          {/snippet}
        </FormField>{:else if draft.kind !== 'installation'}<InputField
          label="API key ID"
          error={errors.resourceId}
          class="mono"
          bind:value={draft.resourceId}
          required
        />{/if}
      {#if draft.kind === 'key_route'}<InputField
          label="Route slug"
          error={errors.route}
          bind:value={draft.route}
          required
        />{/if}
      {#if draft.kind === 'key_end_user' || draft.kind === 'project_end_user'}<FormField
          label="End-user digest"
          error={errors.digest}
        >
          {#snippet control(attributes)}
            <input
              {...attributes}
              bind:value={draft.digest}
              required
              pattern={'[0-9a-f]{64}'}
            /><small>
              Use the digest from end-user lookup, never a raw identifier.
            </small>
          {/snippet}
        </FormField>{/if}
      {#if draft.kind === 'attribution'}<div class="form-field">
          <label for="increase-label">Attribution label</label><input
            id="increase-label"
            bind:value={draft.label}
            required
          />
        </div>
        <div class="form-field">
          <label for="increase-value">Attribution value</label><input
            id="increase-value"
            bind:value={draft.value}
            required
          />
        </div>{/if}
      <SelectField
        label="Budget window"
        error={errors.window}
        bind:value={draft.window}
      >
        {#each Object.entries(budgetWindowLabels) as [value, label] (value)}
          <option {value}>{label}</option>
        {/each}
      </SelectField>
      <InputField
        label="Additional USD"
        error={errors.amount}
        bind:value={draft.amount}
        inputmode="decimal"
        required
      />
      <FormField label="Earlier expiry (optional)" error={errors.expires}>
        {#snippet control(attributes)}
          <input
            {...attributes}
            type="datetime-local"
            bind:value={draft.expires}
          /><small>Your local time. Blank uses the budget-window end.</small>
        {/snippet}
      </FormField>
      <InputField
        label="Reason"
        error={errors.reason}
        bind:value={draft.reason}
        required
        maxlength={256}
      />
    </div>
  </fieldset>
  {#if submitted}<p class="section-help">
      Retry preserves the original request to recover a lost response without
      adding another increase.
    </p>{/if}
  <div class="form-actions">
    <button
      class="button button-secondary"
      type="button"
      disabled={busy}
      onclick={onCancel}
    >
      Cancel
    </button>
    {#if submitted}<button
        class="button button-secondary"
        type="button"
        disabled={busy}
        onclick={onReset}
      >
        Start another request
      </button>{/if}
    <button class="button button-primary" disabled={busy} type="submit">
      {submitted ? 'Retry increase' : 'Create increase'}
    </button>
  </div>
</form>

<style>
  form {
    display: grid;
    gap: var(--space);
  }
  fieldset {
    min-width: 0;
    border: 0;
    padding: 0;
    margin: 0;
  }
  .form-actions {
    justify-content: flex-end;
  }
</style>
