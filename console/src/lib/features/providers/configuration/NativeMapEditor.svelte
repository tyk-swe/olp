<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { IncompleteJSON, nativeEntries, nativeObject, type NativePath } from '#lib/nativeJson.js';
  import type { ConfigurationDraft } from './configurationDraft.svelte.js';
  import type { FieldSchema } from './providerProfiles.js';
  import NativeValueField from './NativeValueField.svelte';
  let {
    draft,
    path,
    title,
    idPrefix,
    fields,
    native = true,
    disabled = false,
    onChange
  }: {
    draft: ConfigurationDraft;
    path: NativePath;
    title: string;
    idPrefix: string;
    fields?: Record<string, FieldSchema>;
    native?: boolean;
    disabled?: boolean;
    onChange: () => void;
  } = $props();
  let name = $state('');
  let issue = $state('');
  const value = $derived(draft.at(path));
  const entries = $derived(nativeObject(value) ? nativeEntries(value) : []);
  const valid = $derived(value === undefined || nativeObject(value));
  const available = $derived(
    fields ? Object.keys(fields).filter((key) => !entries.some(([name]) => name === key)) : undefined
  );
  function add() {
    issue = '';
    if (!name || !valid) {
      issue = 'Choose a field name and correct the current object before adding a value.';
      return;
    }
    if (entries.some(([key]) => key === name)) {
      issue = 'That field already has a value.';
      return;
    }
    if (fields && !Object.hasOwn(fields, name)) {
      issue = 'Choose a field declared by the selected profile.';
      return;
    }
    draft.set(
      [...path, name],
      native ? new IncompleteJSON('', 'Enter a JSON value, or choose native null explicitly.') : ''
    );
    name = '';
    onChange();
  }
</script>

<fieldset class="native-map stack" {disabled}>
  <legend>{title}</legend>
  {#if !valid}
    <FormErrorSummary message="This setting must be a JSON object. Correct the advanced JSON or remove it." />
    <Button
      onclick={() => {
        draft.set(path, undefined);
        onChange();
      }}
    >
      Remove invalid setting
    </Button>
  {/if}
  {#each entries as [key] (key)}
    <NativeValueField
      {draft}
      path={[...path, key]}
      label={`${title}: ${key}`}
      id={`${idPrefix}-${encodeURIComponent(key)}`}
      schema={fields?.[key] ?? (native ? {} : { type: 'string' })}
      {native}
      {disabled}
      {onChange}
    />
  {/each}
  {#if available?.length === 0}<p class="muted">No additional fields are declared here by this profile.</p>
  {:else}
    <div class="add-row">
      {#if available}<SelectField
          label={`${title} field`}
          bind:value={name}
          placeholder="Choose a field"
          options={available.map((option) => ({ value: option, label: fields?.[option]?.title ?? option }))}
        />
      {:else}<InputField label={`${title} field`} bind:value={name} autocomplete="off" />{/if}
      <Button onclick={add} disabled={disabled || !valid}>
        Add {title.toLowerCase()} field
      </Button>
    </div>
  {/if}
  <FormErrorSummary message={issue} />
</fieldset>

<style>
  .native-map {
    min-width: 0;
  }

  legend {
    margin-bottom: 0.75rem;
    font-weight: 500;
  }

  .add-row {
    display: flex;
    flex-wrap: wrap;
    gap: 0.75rem;
    align-items: flex-end;
  }

  .add-row :global(.form-field) {
    flex: 1 1 12rem;
  }
</style>
