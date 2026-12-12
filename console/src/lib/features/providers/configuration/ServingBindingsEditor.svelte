<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { nativeEntries, nativeObject } from '#lib/nativeJson.js';
  import type { ConfigurationDraft } from './configurationDraft.svelte.js';
  import type { FieldSchema } from './providerProfiles.js';
  import type { ProviderProfile } from '#lib/domain/providers/api.js';
  import NativeValueField from './NativeValueField.svelte';
  import OperationDefaultsEditor from './OperationDefaultsEditor.svelte';
  let {
    draft,
    profile,
    schema,
    idPrefix,
    disabled = false,
    onChange
  }: {
    draft: ConfigurationDraft;
    profile: ProviderProfile;
    schema: FieldSchema;
    idPrefix: string;
    disabled?: boolean;
    onChange: () => void;
  } = $props();
  let selected = $state('');
  let name = $state('');
  let issue = $state('');
  const value = $derived(draft.at(['options', 'bindings']));
  const entries = $derived(nativeObject(value) ? nativeEntries(value) : []);
  const active = $derived(entries.some(([key]) => key === selected) ? selected : (entries[0]?.[0] ?? ''));
  const binding = $derived(active ? draft.at(['options', 'bindings', active]) : undefined);
  const fields = $derived(Object.entries(schema.properties ?? {}).filter(([key]) => key !== 'defaults'));
  function add() {
    if (!name) {
      issue = 'Enter the configured upstream model name.';
      return;
    }
    if (entries.some(([key]) => key === name)) {
      issue = 'That model already has a binding.';
      return;
    }
    draft.set(['options', 'bindings', name], {});
    selected = name;
    name = issue = '';
    onChange();
  }
  function label(name: string) {
    return name.replaceAll('_', ' ').replace(/^./, (letter) => letter.toUpperCase());
  }
</script>

<p class="muted">
  Bindings belong to configured upstream model names. Principal, snapshot, region and resource scope are declarations
  until independently observed.
</p>
{#if entries.length}<SelectField
    label="Edit model binding"
    value={active}
    onchange={(event) => (selected = event.currentTarget.value)}
    {disabled}
    options={entries.map(([key]) => ({ value: key, label: key }))}
  />{/if}
{#if active}
  {#if nativeObject(binding)}
    <div class="form-grid">
      {#each fields as [field, definition] (field)}<NativeValueField
          {draft}
          path={['options', 'bindings', active, field]}
          label={`Binding ${label(field)}`}
          id={`${idPrefix}-${encodeURIComponent(active)}-${field}`}
          schema={definition}
          {disabled}
          {onChange}
        />{/each}
    </div>
    <OperationDefaultsEditor
      {draft}
      {profile}
      path={['options', 'bindings', active, 'defaults']}
      idPrefix={`${idPrefix}-${encodeURIComponent(active)}-defaults`}
      {disabled}
      {onChange}
    />
  {:else}<p class="inline-problem" role="alert">
      This binding must be a JSON object. Correct the advanced JSON or remove it.
    </p>{/if}
  <Button
    class="self-start"
    {disabled}
    onclick={() => {
      draft.set(['options', 'bindings', active], undefined);
      onChange();
    }}
  >
    Remove model binding
  </Button>
{/if}
<div class="add-binding">
  <InputField label="New upstream model binding" bind:value={name} {disabled} />
  <Button onclick={add} disabled={disabled || (value !== undefined && !nativeObject(value))}>Add model binding</Button>
</div>
{#if issue}<p class="inline-problem" role="alert">{issue}</p>{/if}

<style>
  .add-binding {
    display: flex;
    gap: 0.75rem;
    align-items: flex-end;
    flex-wrap: wrap;
  }

  .add-binding :global(.form-field) {
    flex: 1 1 15rem;
  }
</style>
