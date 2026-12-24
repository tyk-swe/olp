<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import DateTimeField from '#lib/components/DateTimeField.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { stateTitle } from '#lib/format.js';
  import { OPERATION_KINDS } from '#lib/management/enums.js';
  import { additionalTokenFields, primaryTokenFields, type CalculatorForm } from './calculatorUsage.js';
  import type { listProviders } from '#lib/domain/providers/api.js';

  let {
    form = $bindable(),
    providers,
    projects,
    busy,
    onSubmit
  }: {
    form: CalculatorForm;
    providers: Awaited<ReturnType<typeof listProviders>>;
    projects: readonly { id: string; name: string }[];
    busy: boolean;
    onSubmit: () => void;
  } = $props();

  const operationOptions = OPERATION_KINDS.map((value) => ({ value, label: stateTitle(value) }));
</script>

<form
  class="usage-form stack"
  onsubmit={(event) => {
    event.preventDefault();
    onSubmit();
  }}
>
  <div class="form-grid">
    <SelectField
      label="Provider"
      options={providers.map((provider) => ({ value: provider.id, label: provider.name }))}
      bind:value={form.providerId}
    />
    <InputField label="Model" bind:value={form.model} />
    <SelectField label="Operation" options={operationOptions} bind:value={form.operation} />
    {#each primaryTokenFields as [key, label] (key)}
      <InputField {label} inputmode="numeric" bind:value={form.tokens[key]} />
    {/each}
    <InputField label="Media units" inputmode="decimal" bind:value={form.mediaUnits} />
    <DateTimeField label="Started at" bind:value={form.startedAt} />
    <SelectField
      label="Consumer project"
      placeholder="Installation card"
      options={projects.map((project) => ({ value: project.id, label: project.name }))}
      bind:value={form.projectId}
    />
  </div>
  <Advanced label="More usage" defer={false}>
    <div class="form-grid">
      {#each additionalTokenFields as [key, label] (key)}
        <InputField {label} inputmode="numeric" bind:value={form.tokens[key]} />
      {/each}
    </div>
    {#each form.toolCalls as row, index (index)}
      <div class="tool-call-row">
        <InputField compact label="Tool name" placeholder="Tool name" bind:value={row.name} />
        <InputField compact label="Calls" inputmode="numeric" bind:value={row.count} />
        <Button
          variant="quiet"
          small
          aria-label="Remove tool call"
          onclick={() => (form.toolCalls = form.toolCalls.filter((_, at) => at !== index))}
        >
          Remove
        </Button>
      </div>
    {/each}
    <div>
      <Button small onclick={() => (form.toolCalls = [...form.toolCalls, { name: '', count: '1' }])}>
        Add tool call
      </Button>
    </div>
  </Advanced>
  <CheckField label="Batch discount applies" bind:checked={form.batch} />
  <CheckField label="Successful attempt" bind:checked={form.successful} />
  <FormActions submit="Quote" busyLabel="Pricing…" {busy} />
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
