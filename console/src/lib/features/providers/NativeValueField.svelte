<script lang="ts">
  import { IncompleteJSON, type NativePath } from '#lib/nativeJson.js';
  import { captureResult } from '#lib/editing/result.js';
  import type { ConfigurationDraft } from './configurationDraft.svelte';
  import type { FieldSchema } from './providerProfiles';
  let {
    draft,
    path,
    label,
    id,
    schema = {},
    disabled = false,
    native = false,
    required = false,
    problem = '',
    onChange
  }: {
    draft: ConfigurationDraft;
    path: NativePath;
    label: string;
    id: string;
    schema?: FieldSchema;
    disabled?: boolean;
    native?: boolean;
    /** Whether the configuration must set this value. */
    required?: boolean;
    /** What the server reported wrong with the value, if anything. */
    problem?: string;
    onChange: () => void;
  } = $props();
  let actionIssue = $state('');
  const value = $derived(draft.at(path));
  const present = $derived(value !== undefined);
  const issue = $derived(
    actionIssue ||
      (value instanceof IncompleteJSON ? value.issue : '') ||
      problem
  );
  const stringField = $derived(schema.type === 'string' && !native);
  const choices = $derived(
    stringField && Array.isArray(schema.enum)
      ? schema.enum.filter((choice) => typeof choice === 'string')
      : []
  );
  const multiline = $derived(stringField && path.at(-1) === 'trust_roots_pem');
  const source = $derived(
    stringField ? (typeof value === 'string' ? value : '') : draft.json(path)
  );
  function edit(source: string) {
    actionIssue = '';
    const result = captureResult(() =>
      stringField ? draft.set(path, source) : draft.setJSON(path, source)
    );
    if (!result.ok) {
      actionIssue =
        result.error instanceof Error
          ? result.error.message
          : 'Correct the advanced configuration first.';
      return;
    }
    onChange();
  }
  function remove() {
    draft.set(path, undefined);
    onChange();
  }
  function setNull() {
    draft.set(path, null);
    onChange();
  }
</script>

<div class="form-field">
  <div class="field-heading">
    <label for={id}>{label}</label>
    <span class="presence">
      {present
        ? value === null
          ? 'Native null'
          : 'Configured'
        : required
          ? 'Required'
          : 'Not configured'}
    </span>
  </div>
  {#if choices.length}
    <select
      {id}
      value={source}
      onchange={(event) => edit(event.currentTarget.value)}
      {disabled}
      {required}
      aria-invalid={Boolean(issue)}
      aria-describedby={`${id}-help`}
    >
      <option value="" disabled>Choose a value</option>
      {#if source && !choices.includes(source)}<option value={source}>
          {source}
        </option>{/if}
      {#each choices as choice (choice)}<option value={choice}>
          {choice}
        </option>{/each}
    </select>
  {:else if multiline}
    <textarea
      {id}
      class="mono"
      value={source}
      oninput={(event) => edit(event.currentTarget.value)}
      rows="4"
      spellcheck="false"
      {disabled}
      aria-describedby={`${id}-help`}></textarea>
  {:else if native}
    <textarea
      {id}
      class="mono"
      value={source}
      oninput={(event) => edit(event.currentTarget.value)}
      rows={source.length > 100 || source.includes('\n') ? 5 : 2}
      spellcheck="false"
      {disabled}
      aria-invalid={Boolean(issue)}
      aria-describedby={`${id}-help`}></textarea>
  {:else}
    <input
      {id}
      type={schema.format === 'uri' ? 'url' : 'text'}
      value={source}
      oninput={(event) => edit(event.currentTarget.value)}
      {disabled}
      {required}
      aria-invalid={Boolean(issue)}
      aria-describedby={`${id}-help`}
      inputmode={schema.type === 'integer' ? 'numeric' : undefined}
    />
  {/if}
  <small id={`${id}-help`}>
    {#if issue}<span role="alert">{issue}</span>
    {:else if schema.description}{schema.description}
    {:else if native}Enter a JSON value. Null, zero, false, empty strings and
      arrays remain distinct.
    {:else if schema.minimum !== undefined}Allowed range: {schema.minimum}–{schema.maximum}.
    {:else if required}Set a value; it is required.
    {:else}Leave unconfigured to use the profile's ordinary behavior.{/if}
  </small>
  <div class="field-actions">
    {#if native}<button
        class="button button-quiet button-sm"
        type="button"
        onclick={setNull}
        {disabled}
      >
        Use native null
      </button>{/if}
    <button
      class="button button-quiet button-sm"
      type="button"
      onclick={remove}
      disabled={disabled || !present}
    >
      Remove value
    </button>
  </div>
</div>

<style>
  .field-heading {
    display: flex;
    justify-content: space-between;
    align-items: baseline;
    gap: 1rem;
  }

  .presence {
    font-size: var(--text-caption);
    color: var(--foreground-muted);
  }

  .field-actions {
    display: flex;
    gap: 0.25rem;
    flex-wrap: wrap;
  }

  [role='alert'] {
    color: var(--danger);
  }
</style>
