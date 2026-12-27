<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import DateTimeField from '#lib/components/DateTimeField.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InlineQueryError from '#lib/components/InlineQueryError.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import { stateTitle } from '#lib/format.js';
  import { OPERATION_KINDS } from '#lib/management/enums.js';
  import {
    additionalTokenFields,
    primaryTokenFields,
    type CalculatorField,
    type CalculatorForm
  } from './calculatorUsage.js';
  import type { listProviders } from '#lib/domain/providers/api.js';

  const id = $props.id();

  let {
    form = $bindable(),
    providers,
    projects,
    projectsQuery,
    errors = {},
    busy,
    disabled = false,
    onSubmit
  }: {
    form: CalculatorForm;
    providers: Awaited<ReturnType<typeof listProviders>>;
    projects: readonly { id: string; name: string }[];
    projectsQuery?: { isError: boolean; error: unknown; isFetching?: boolean; refetch: () => Promise<unknown> };
    errors?: FieldErrors<CalculatorField>;
    busy: boolean;
    disabled?: boolean;
    onSubmit: () => void;
  } = $props();

  const operationOptions = OPERATION_KINDS.map((value) => ({ value, label: stateTitle(value) }));
  const tokenSharesErrorId = `${id}-token-shares-error`;
  const tokenSharesExternalId = $derived(errors.tokenShares ? tokenSharesErrorId : undefined);
  let formEl = $state<HTMLFormElement>();

  function removeToolCall(index: number, origin?: Element | null) {
    form.toolCalls = form.toolCalls.filter((_, at) => at !== index);
    void focusAfterRemoval({
      index,
      origin,
      container: () => formEl,
      getItems: () => formEl?.querySelectorAll<HTMLButtonElement>('[data-remove-tool-call]'),
      fallback: '[data-add-tool-call]'
    });
  }
</script>

<form
  class="usage-form stack"
  novalidate
  bind:this={formEl}
  onsubmit={(event) => {
    event.preventDefault();
    onSubmit();
  }}
>
  <div class="form-grid">
    <SelectField
      label="Provider"
      error={errors.providerId}
      options={providers.map((provider) => ({ value: provider.id, label: provider.name }))}
      bind:value={form.providerId}
    />
    <InputField label="Model" error={errors.model} bind:value={form.model} />
    <SelectField label="Operation" options={operationOptions} bind:value={form.operation} />
    {#each primaryTokenFields as [key, label] (key)}
      <InputField
        {label}
        inputmode="numeric"
        error={errors[key]}
        externalErrorId={tokenSharesExternalId}
        bind:value={form.tokens[key]}
      />
    {/each}
    <InputField label="Media units" inputmode="decimal" bind:value={form.mediaUnits} />
    <DateTimeField label="Started at" error={errors.startedAt} bind:value={form.startedAt} />
    <FormField label="Consumer project">
      {#snippet control(attributes)}
        <SelectField
          inline
          {...attributes}
          label="Consumer project"
          placeholder="Installation card"
          options={projects.map((project) => ({ value: project.id, label: project.name }))}
          bind:value={form.projectId}
        />
        {#if projectsQuery}
          <InlineQueryError query={projectsQuery} />
        {/if}
      {/snippet}
    </FormField>
  </div>
  <FieldError id={tokenSharesErrorId} message={errors.tokenShares} />
  <Advanced label="More usage" defer={false}>
    <div class="form-grid">
      {#each additionalTokenFields as [key, label] (key)}
        <InputField
          {label}
          inputmode="numeric"
          error={errors[key]}
          externalErrorId={tokenSharesExternalId}
          bind:value={form.tokens[key]}
        />
      {/each}
    </div>
    {#each form.toolCalls as row, index (index)}
      <div class="tool-call-row">
        <InputField compact label="Tool name" placeholder="Tool name" bind:value={row.name} />
        <InputField
          compact
          label="Calls"
          inputmode="numeric"
          error={errors[`toolCalls.${index}.count`]}
          bind:value={row.count}
        />
        <Button
          variant="quiet"
          small
          data-remove-tool-call
          srContext={`tool call ${row.name.trim() || index + 1}`}
          onclick={(event) => removeToolCall(index, event.currentTarget)}
        >
          Remove
        </Button>
      </div>
    {/each}
    <div>
      <Button small data-add-tool-call onclick={() => (form.toolCalls = [...form.toolCalls, { name: '', count: '1' }])}>
        Add tool call
      </Button>
    </div>
  </Advanced>
  <CheckField label="Batch discount applies" bind:checked={form.batch} />
  <CheckField label="Successful attempt" bind:checked={form.successful} />
  <FormActions submit="Quote" busyLabel="Pricing…" {busy} {disabled} />
</form>

<style>
  .tool-call-row {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 7rem auto;
    align-items: end;
    gap: var(--space-tight);
  }

  .tool-call-row :global(button) {
    min-height: var(--control-height);
  }
</style>
