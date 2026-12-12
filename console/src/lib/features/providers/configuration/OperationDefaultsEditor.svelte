<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { nativeEntries, nativeObject, type NativePath } from '#lib/nativeJson.js';
  import type { ConfigurationDraft } from './configurationDraft.svelte.js';
  import { operationFields } from './profiles.js';
  import type { ProviderProfile } from '#lib/domain/providers/api.js';
  import NativeMapEditor from './NativeMapEditor.svelte';
  let {
    draft,
    profile,
    path,
    idPrefix,
    disabled = false,
    onChange
  }: {
    draft: ConfigurationDraft;
    profile: ProviderProfile;
    path: NativePath;
    idPrefix: string;
    disabled?: boolean;
    onChange: () => void;
  } = $props();
  let operation = $state('');
  const value = $derived(draft.at(path));
  const entries = $derived(nativeObject(value) ? nativeEntries(value) : []);
  const available = $derived(profile.operations.filter((name) => !entries.some(([key]) => key === name)));
  function add() {
    if (!operation) return;
    const dialect = profile.operation_dialects[operation];
    if (dialect == null) return;
    draft.set([...path, operation], { dialect, values: {}, native_options: {} });
    operation = '';
    onChange();
  }
</script>

<div class="defaults-editor stack">
  <p class="muted">
    Defaults fill omitted client fields. A client value, including native null, wins. Arrays and schema definitions
    replace as whole values.
  </p>
  {#if value !== undefined && !nativeObject(value)}<p class="inline-problem" role="alert">
      Operation defaults must be a JSON object. Correct the advanced JSON.
    </p>{/if}
  {#each entries as [name, settings] (name)}
    {@const dialect = profile.operation_dialects[name]}
    <details open class="operation">
      <summary>{name} defaults</summary>
      {#if nativeObject(settings)}
        <p class="dialect">
          Dialect: <code>
            {draft.text([...path, name, 'dialect']) || 'not configured'}
          </code>
        </p>
        {#if draft.text([...path, name, 'dialect']) !== dialect}
          <p class="inline-problem" role="alert">
            This default set does not match the selected profile's operation dialect.
          </p>
          {#if dialect}<Button
              {disabled}
              onclick={() => {
                draft.set([...path, name, 'dialect'], dialect);
                onChange();
              }}
            >
              Use selected operation dialect
            </Button>{/if}
        {/if}
        <NativeMapEditor
          {draft}
          path={[...path, name, 'values']}
          title={`${name} controls`}
          idPrefix={`${idPrefix}-${encodeURIComponent(name)}-controls`}
          fields={operationFields(profile, name)}
          {disabled}
          {onChange}
        />
        <NativeMapEditor
          {draft}
          path={[...path, name, 'native_options']}
          title={`${name} native options`}
          idPrefix={`${idPrefix}-${encodeURIComponent(name)}-native`}
          {disabled}
          {onChange}
        />
      {:else}<p class="inline-problem" role="alert">
          The default set must be an object with a dialect. Correct the advanced JSON or remove this set.
        </p>{/if}
      <Button
        {disabled}
        onclick={() => {
          draft.set([...path, name], undefined);
          onChange();
        }}
      >
        Remove {name} defaults
      </Button>
    </details>
  {/each}
  <div class="add-operation">
    <SelectField
      label="Operation for defaults"
      bind:value={operation}
      disabled={disabled || !available.length}
      placeholder="Choose an operation"
      options={available.map((name) => ({ value: name, label: name }))}
    />
    <Button onclick={add} disabled={disabled || !operation || (value !== undefined && !nativeObject(value))}>
      Add operation defaults
    </Button>
  </div>
</div>

<style>
  .dialect {
    color: var(--foreground-muted);
  }

  .operation {
    padding-top: 0.75rem;
    border-top: 1px solid var(--border-hairline);
  }

  summary {
    font-weight: 500;
  }

  .operation > p,
  .operation > :global(.button),
  .operation > :global(.native-map) {
    margin-top: 0.75rem;
  }

  .add-operation {
    display: flex;
    gap: 0.75rem;
    align-items: flex-end;
    flex-wrap: wrap;
  }

  .add-operation :global(.form-field) {
    flex: 1 1 12rem;
  }
</style>
