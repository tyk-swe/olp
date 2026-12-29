<script lang="ts">
  import CheckField from '#lib/components/CheckField.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import Button from '#lib/components/Button.svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import { FIELDS } from '#lib/copy/glossary.js';
  import { limitTemplateOptions } from '#lib/domain/options.js';
  import LimitFields from '#lib/features/budgets/LimitFields.svelte';
  import { limitForm } from '#lib/features/budgets/limitForm.js';
  import { type PolicyForm } from './policy';
  let {
    form = $bindable(),
    prefix,
    projectId = '',
    disabled = false,
    hideInlineOverrides = false
  }: {
    form: PolicyForm;
    prefix: string;
    projectId?: string;
    disabled?: boolean;
    hideInlineOverrides?: boolean;
  } = $props();

  const trimmedProjectId = $derived(projectId.trim());
  let policyEl = $state<HTMLFieldSetElement>();

  function removeOverride(id: string, index: number, origin?: Element | null) {
    form.overrides = form.overrides.filter((row) => row.id !== id);
    void focusAfterRemoval({
      index,
      origin,
      container: () => policyEl,
      getItems: () => policyEl?.querySelectorAll<HTMLButtonElement>('[data-remove-override]'),
      fallback: '.add-override'
    });
  }
</script>

<fieldset class="policy" bind:this={policyEl} {disabled}>
  <legend>Per-end-user limits</legend>
  <CheckField bind:checked={form.enabled} label="Enable end-user policy" />
  {#if form.enabled}{#if trimmedProjectId}
      <FormField label="End-user limit template" hint="Blank detaches template.">
        {#snippet control(attributes)}
          {#key trimmedProjectId}
            <EntityPicker
              {...attributes}
              source={limitTemplateOptions(trimmedProjectId)}
              emptyLabel="Choose a limit template"
              allowCustom
              {disabled}
              manualLabel="Enter template name"
              manualPlaceholder="Template name"
              bind:value={form.limitTemplate}
            />
          {/key}
        {/snippet}
      </FormField>
    {:else}
      <InputField
        label="End-user limit template"
        bind:value={form.limitTemplate}
        {disabled}
        hint="Blank detaches template."
      />
    {/if}
    <p class="section-help">Blank = unlimited.</p>
    <LimitFields allowInheritedBasis bind:form={form.defaults} {prefix} />
    {#if !hideInlineOverrides}
      <Advanced label="End-user hash overrides and blocking">
        {#each form.overrides as override, index (override.id)}
          <fieldset class="override">
            <legend>Override {index + 1}</legend>
            <InputField
              label={FIELDS.endUserHash.label}
              hint={FIELDS.endUserHash.hint}
              bind:value={override.digest}
              spellcheck="false"
              autocomplete="off"
            />
            <LimitFields allowInheritedBasis bind:form={override.limits} prefix={`${prefix}-${override.id}`} />
            <Button
              variant="quiet"
              small
              data-remove-override
              onclick={(event) => removeOverride(override.id, index, event.currentTarget)}
            >
              Remove override {index + 1}
            </Button>
          </fieldset>
        {/each}
        <Button
          small
          class="add-override"
          disabled={form.overrides.length >= 256}
          onclick={() => form.overrides.push({ id: crypto.randomUUID(), digest: '', limits: limitForm(undefined, '') })}
        >
          Add end-user hash override
        </Button>
        <TextareaField
          label="Blocked end-user hashes"
          bind:value={form.blocked}
          rows={3}
          spellcheck={false}
          hint="One lowercase SHA-256 hash per line (max 256); look them up in Usage or Requests."
        />
      </Advanced>
    {/if}
  {/if}
</fieldset>

<style>
  .policy {
    margin: 1rem 0;
  }

  .override {
    padding: var(--space) 0 0;
    border-top: 1px solid var(--border-hairline);
  }

  .override > :global(button) {
    margin-top: var(--space);
  }

  .policy :global(.add-override) {
    justify-self: start;
  }
</style>
