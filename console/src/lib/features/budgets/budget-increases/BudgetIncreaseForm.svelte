<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import DateTimeField from '#lib/components/DateTimeField.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { FIELDS } from '#lib/copy/glossary.js';
  import type { EntitySource } from '#lib/components/entityOptions.js';
  import { routeSlugOptions } from '#lib/domain/options.js';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import type { IncreaseInput } from './api';
  import { budgetWindowLabels, type IncreaseDraft, type IncreaseField } from './increaseDraft';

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
    ...(canOrganize ? [{ value: 'organization' as const, label: 'Organization' }] : []),
    ...(canInstall ? [{ value: 'installation' as const, label: 'Installation' }] : [])
  ]);
</script>

<form novalidate class="stack" onsubmit={onSubmit}>
  <FormRequiredLegend />
  <fieldset disabled={busy || submitted !== null}>
    <div class="form-grid">
      <SelectField label="Budget boundary" error={errors.kind} options={targets} bind:value={draft.kind} />
      {#if targetPicker}<FormField label={targetPicker.label} error={errors.resourceId} required>
          {#snippet control(attributes)}
            {#key targetPicker.source}<EntityPicker
                {...attributes}
                source={targetPicker.source}
                bind:value={draft.resourceId}
                emptyLabel="Choose one"
              />{/key}
          {/snippet}
        </FormField>{:else if draft.kind !== 'installation'}<InputField
          label="API key ID"
          error={errors.resourceId}
          class="mono"
          bind:value={draft.resourceId}
          required
        />{/if}
      {#if draft.kind === 'key_route'}<FormField label="Route slug" error={errors.route} required>
          {#snippet control(attributes)}
            <EntityPicker
              {...attributes}
              source={routeSlugOptions}
              bind:value={draft.route}
              emptyLabel="Choose a route"
            />
          {/snippet}
        </FormField>{/if}
      {#if draft.kind === 'key_end_user' || draft.kind === 'project_end_user'}<InputField
          label={FIELDS.endUserHash.label}
          error={errors.digest}
          hint={FIELDS.endUserHash.hint}
          required
          bind:value={draft.digest}
        />{/if}
      {#if draft.kind === 'attribution'}<InputField
          label="Attribution label"
          error={errors.label}
          required
          bind:value={draft.label}
        />
        <InputField label="Attribution value" error={errors.value} required bind:value={draft.value} />{/if}
      <SelectField label="Budget window" error={errors.window} options={budgetWindowLabels} bind:value={draft.window} />
      <InputField label="Additional USD" error={errors.amount} bind:value={draft.amount} inputmode="decimal" required />
      <DateTimeField
        label="Earlier expiry (optional)"
        error={errors.expires}
        hint="Blank = window end."
        bind:value={draft.expires}
      />
      <InputField label="Reason" error={errors.reason} bind:value={draft.reason} required />
    </div>
  </fieldset>
  <div class="form-actions">
    <Button disabled={busy} onclick={onCancel}>Cancel</Button>
    {#if submitted}<Button disabled={busy} busy={false} onclick={onReset}>Start another request</Button>{/if}
    <Button variant="primary" {busy} type="submit">
      {submitted ? 'Retry increase' : 'Create increase'}
    </Button>
  </div>
</form>

<style>
  .form-actions {
    justify-content: flex-end;
  }
</style>
