<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import { stateTitle } from '#lib/format.js';
  import { operationKinds } from './history/api.js';
  import type { listProviders } from '#lib/domain/providers/api.js';
  import type { Project } from '#lib/domain/projects/api.js';

  let {
    providerId = $bindable(),
    model = $bindable(),
    operation = $bindable(),
    inputTokens = $bindable(),
    outputTokens = $bindable(),
    cachedInputTokens = $bindable(),
    cacheWriteTokens = $bindable(),
    cacheWrite5mTokens = $bindable(),
    cacheWrite1hTokens = $bindable(),
    audioInputTokens = $bindable(),
    cachedAudioInputTokens = $bindable(),
    audioOutputTokens = $bindable(),
    imageInputTokens = $bindable(),
    cachedImageInputTokens = $bindable(),
    imageOutputTokens = $bindable(),
    mediaUnits = $bindable(),
    startedAt = $bindable(),
    projectId = $bindable(),
    batch = $bindable(),
    successful = $bindable(),
    toolCalls = $bindable(),
    providers,
    projects,
    busy,
    onSubmit
  }: {
    providerId: string;
    model: string;
    operation: string;
    inputTokens: string;
    outputTokens: string;
    cachedInputTokens: string;
    cacheWriteTokens: string;
    cacheWrite5mTokens: string;
    cacheWrite1hTokens: string;
    audioInputTokens: string;
    cachedAudioInputTokens: string;
    audioOutputTokens: string;
    imageInputTokens: string;
    cachedImageInputTokens: string;
    imageOutputTokens: string;
    mediaUnits: string;
    startedAt: string;
    projectId: string;
    batch: boolean;
    successful: boolean;
    toolCalls: { name: string; count: string }[];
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
      <select bind:value={providerId}>
        {#each providers as provider (provider.id)}<option value={provider.id}>
            {provider.name}
          </option>{/each}
      </select>
    </label>
    <label class="form-field">
      Model
      <input bind:value={model} />
    </label>
    <label class="form-field">
      Operation
      <select bind:value={operation}>
        {#each operationKinds as option (option)}<option value={option}>
            {stateTitle(option)}
          </option>{/each}
      </select>
    </label>
    <label class="form-field">
      Input tokens
      <input bind:value={inputTokens} inputmode="numeric" />
    </label>
    <label class="form-field">
      Output tokens
      <input bind:value={outputTokens} inputmode="numeric" />
    </label>
    <label class="form-field">
      Cached input tokens
      <input bind:value={cachedInputTokens} inputmode="numeric" />
    </label>
    <label class="form-field">
      Media units
      <input bind:value={mediaUnits} inputmode="decimal" />
    </label>
    <label class="form-field">
      Started at
      <input type="datetime-local" bind:value={startedAt} />
    </label>
    <label class="form-field">
      Consumer project
      <select bind:value={projectId}>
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
      <label class="form-field">
        Cache write tokens
        <input bind:value={cacheWriteTokens} inputmode="numeric" />
      </label>
      <label class="form-field">
        5-minute cache writes
        <input bind:value={cacheWrite5mTokens} inputmode="numeric" />
      </label>
      <label class="form-field">
        1-hour cache writes
        <input bind:value={cacheWrite1hTokens} inputmode="numeric" />
      </label>
      <label class="form-field">
        Audio input tokens
        <input bind:value={audioInputTokens} inputmode="numeric" />
      </label>
      <label class="form-field">
        Cached audio input tokens
        <input bind:value={cachedAudioInputTokens} inputmode="numeric" />
      </label>
      <label class="form-field">
        Audio output tokens
        <input bind:value={audioOutputTokens} inputmode="numeric" />
      </label>
      <label class="form-field">
        Image input tokens
        <input bind:value={imageInputTokens} inputmode="numeric" />
      </label>
      <label class="form-field">
        Cached image input tokens
        <input bind:value={cachedImageInputTokens} inputmode="numeric" />
      </label>
      <label class="form-field">
        Image output tokens
        <input bind:value={imageOutputTokens} inputmode="numeric" />
      </label>
    </div>
    {#each toolCalls as row, index (index)}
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
          onclick={() => toolCalls.splice(index, 1)}
        >
          Remove
        </button>
      </div>
    {/each}
    <div>
      <button
        type="button"
        class="button button-secondary button-sm"
        onclick={() => toolCalls.push({ name: '', count: '1' })}
      >
        Add tool call
      </button>
    </div>
  </Advanced>
  <label class="check-field">
    <input type="checkbox" bind:checked={batch} />Batch discount applies
  </label>
  <label class="check-field">
    <input type="checkbox" bind:checked={successful} />Successful attempt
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
