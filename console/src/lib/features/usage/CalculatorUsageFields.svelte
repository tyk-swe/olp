<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import { stateTitle } from '#lib/format.js';
  import { operationKinds } from './history/api.js';
  import {
    additionalTokenFields,
    primaryTokenFields,
    type CalculatorForm
  } from './calculatorUsage';
  import type { listProviders } from '#lib/domain/providers/api.js';
  import type { Project } from '#lib/domain/projects/api.js';

  let {
    form = $bindable(),
    providers,
    projects,
    busy,
    onSubmit
  }: {
    form: CalculatorForm;
    providers: Awaited<ReturnType<typeof listProviders>>;
    projects: Project[];
    busy: boolean;
    onSubmit: () => void;
  } = $props();
</script>

<form
  class="usage-form"
  onsubmit={(event) => {
    event.preventDefault();
    onSubmit();
  }}
>
  <div class="form-grid">
    <label class="form-field">
      Provider
      <select bind:value={form.providerId}>
        {#each providers as provider (provider.id)}<option value={provider.id}>
            {provider.name}
          </option>{/each}
      </select>
    </label>
    <label class="form-field">
      Model
      <input bind:value={form.model} />
    </label>
    <label class="form-field">
      Operation
      <select bind:value={form.operation}>
        {#each operationKinds as option (option)}<option value={option}>
            {stateTitle(option)}
          </option>{/each}
      </select>
    </label>
    {#each primaryTokenFields as [key, label] (key)}
      <label class="form-field">
        {label}
        <input bind:value={form.tokens[key]} inputmode="numeric" />
      </label>
    {/each}
    <label class="form-field">
      Media units
      <input bind:value={form.mediaUnits} inputmode="decimal" />
    </label>
    <label class="form-field">
      Started at
      <input type="datetime-local" bind:value={form.startedAt} />
    </label>
    <label class="form-field">
      Consumer project
      <select bind:value={form.projectId}>
        <option value="">
          Installation card
        </option>{#each projects as project (project.id)}<option
            value={project.id}
          >
            {project.name}
          </option>{/each}
      </select>
    </label>
  </div>
  <Advanced label="More usage">
    <div class="form-grid">
      {#each additionalTokenFields as [key, label] (key)}
        <label class="form-field">
          {label}
          <input bind:value={form.tokens[key]} inputmode="numeric" />
        </label>
      {/each}
    </div>
    {#each form.toolCalls as row, index (index)}
      <div class="tool-call-row">
        <input
          bind:value={row.name}
          aria-label="Tool name"
          placeholder="Tool name"
        />
        <input
          bind:value={row.count}
          aria-label="Calls"
          inputmode="numeric"
          placeholder="Count"
        />
        <button
          type="button"
          class="text-button"
          aria-label="Remove tool call"
          onclick={() =>
            (form.toolCalls = form.toolCalls.filter((_, at) => at !== index))}
        >
          Remove
        </button>
      </div>
    {/each}
    <div>
      <button
        type="button"
        class="button button-secondary button-sm"
        onclick={() =>
          (form.toolCalls = [...form.toolCalls, { name: '', count: '1' }])}
      >
        Add tool call
      </button>
    </div>
  </Advanced>
  <label class="check-field">
    <input type="checkbox" bind:checked={form.batch} />Batch discount applies
  </label>
  <label class="check-field">
    <input type="checkbox" bind:checked={form.successful} />Successful attempt
  </label>
  <div class="form-actions">
    <button
      class="button button-primary"
      type="submit"
      disabled={busy}
      aria-busy={busy}
    >
      {busy ? 'Pricing…' : 'Quote'}
    </button>
  </div>
</form>

<style>
  .usage-form {
    display: grid;
    gap: var(--space);
  }
  .tool-call-row {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 7rem auto;
    align-items: center;
    gap: var(--space-tight);
  }
</style>
