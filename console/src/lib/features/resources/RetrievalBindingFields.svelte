<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import KeyValueField from '#lib/components/KeyValueField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { apiKeyOptions, projectOptions, routeSlugOptions } from '#lib/domain/options.js';
  import { isJsonObject, parseJsonObject } from '#lib/editing/json.js';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import type { RetrievalBindingForm } from './lifecycle';
  import { retrievalBackendLabels, type RetrievalBindingField } from './retrievalBindingDraft';

  let {
    draft = $bindable(),
    errors,
    existing
  }: { draft: RetrievalBindingForm; errors: FieldErrors<RetrievalBindingField>; existing: boolean } = $props();

  let textField = $state('');
  let idField = $state('');
  let titleField = $state('');
  let urlField = $state('');
  let searchField = $state('');
  let metadataJson = $state('');
  let lastSyncedJson = '';

  const requiresTextAndId = $derived(draft.backend === 'azure_ai_search');
  const parsedFields = $derived(parseJsonObject(draft.fields));
  const invalidJson = $derived(Boolean(draft.fields.trim()) && parsedFields === null);

  function syncFromJson(jsonText: string) {
    const obj = parseJsonObject(jsonText);
    if (!obj) return;
    textField = typeof obj.text === 'string' ? obj.text : '';
    idField = typeof obj.id === 'string' ? obj.id : '';
    titleField = typeof obj.title === 'string' ? obj.title : '';
    urlField = typeof obj.url === 'string' ? obj.url : '';
    searchField =
      Array.isArray(obj.search) && obj.search.every((item): item is string => typeof item === 'string')
        ? obj.search.join(', ')
        : '';
    metadataJson =
      isJsonObject(obj.metadata) && Object.keys(obj.metadata).length > 0 ? JSON.stringify(obj.metadata, null, 2) : '';
  }

  $effect(() => {
    if (draft.fields !== lastSyncedJson) {
      lastSyncedJson = draft.fields;
      if (draft.fields.trim()) {
        syncFromJson(draft.fields);
      } else {
        textField = '';
        idField = '';
        titleField = '';
        urlField = '';
        searchField = '';
        metadataJson = '';
      }
    }
  });

  function writeFields(mutate: (merged: Record<string, unknown>) => void) {
    const base = parseJsonObject(draft.fields) ?? {};
    const merged: Record<string, unknown> = { ...base };
    mutate(merged);
    const serialized = Object.keys(merged).length > 0 ? JSON.stringify(merged, null, 2) : '{}';
    lastSyncedJson = serialized;
    draft.fields = serialized;
  }

  function updateStringField(key: 'text' | 'id' | 'title' | 'url', next: string) {
    if (key === 'text') textField = next;
    else if (key === 'id') idField = next;
    else if (key === 'title') titleField = next;
    else urlField = next;

    writeFields((merged) => {
      if (next) merged[key] = next;
      else delete merged[key];
    });
  }

  function updateSearch(next: string) {
    searchField = next;
    const parts = next
      .split(',')
      .map((item) => item.trim())
      .filter(Boolean);
    writeFields((merged) => {
      if (parts.length > 0) merged.search = parts;
      else delete merged.search;
    });
  }

  function updateMetadata(nextJson: string) {
    metadataJson = nextJson;
    if (!nextJson.trim()) {
      writeFields((merged) => {
        delete merged.metadata;
      });
      return;
    }
    const parsed = parseJsonObject(nextJson);
    if (!parsed) return;
    writeFields((merged) => {
      if (Object.keys(parsed).length > 0) merged.metadata = parsed;
      else delete merged.metadata;
    });
  }
</script>

<div class="form-grid">
  <InputField label="Name" error={errors.name} bind:value={draft.name} required maxlength={100} />
  <FormField label="Owning project ID" error={errors.project}>
    {#snippet control(attributes)}
      <EntityPicker
        {...attributes}
        source={projectOptions}
        emptyLabel="Choose a project"
        bind:value={draft.project}
        required
        readonly={existing}
      />
    {/snippet}
  </FormField>
  <FormField label="Route">
    {#snippet control(attributes)}
      <EntityPicker
        {...attributes}
        source={routeSlugOptions}
        emptyLabel="Choose a route"
        bind:value={draft.route}
        required
      />
    {/snippet}
  </FormField>
  <InputField label="Target ID" error={errors.target} class="mono" bind:value={draft.target} required />
  <SelectField label="Backend" options={retrievalBackendLabels} bind:value={draft.backend} />
  <InputField label="Backend resource" error={errors.resource} class="mono" bind:value={draft.resource} required />
</div>
<p class="section-help">Native Knowledge Base ID, RAG corpus name, or search index.</p>

<div class="field-mappings stack">
  {#if invalidJson}
    <p class="section-help">Fix the JSON in Edit as JSON to resume editing field mappings here.</p>
  {:else}
    <div class="form-grid">
      <InputField
        label="Text field"
        class="mono"
        placeholder="content"
        required={requiresTextAndId}
        value={textField}
        oninput={(event) => updateStringField('text', event.currentTarget.value)}
      />
      <InputField
        label="ID field"
        class="mono"
        placeholder="id"
        required={requiresTextAndId}
        value={idField}
        oninput={(event) => updateStringField('id', event.currentTarget.value)}
      />
      <InputField
        label="Title field"
        class="mono"
        placeholder="title"
        value={titleField}
        oninput={(event) => updateStringField('title', event.currentTarget.value)}
      />
      <InputField
        label="URL field"
        class="mono"
        placeholder="url"
        value={urlField}
        oninput={(event) => updateStringField('url', event.currentTarget.value)}
      />
      <InputField
        label="Search fields"
        class="mono"
        full
        placeholder="title, content"
        hint="Comma-separated searchable backend fields."
        value={searchField}
        oninput={(event) => updateSearch(event.currentTarget.value)}
      />
    </div>
    <KeyValueField
      label="Metadata filter mappings"
      hint="Map filter keys under metadata. Azure requires text and id."
      keyPlaceholder="filter_key"
      valuePlaceholder="backend_field"
      showJson={false}
      value={metadataJson}
      onChange={updateMetadata}
    />
  {/if}
  <Advanced label="Edit as JSON" open={Boolean(errors.fields)} defer={false}>
    <JsonField
      label="Field mappings (JSON)"
      rootType="object"
      error={errors.fields}
      template={'{\n  "text": "content",\n  "id": "id",\n  "metadata": {}\n}'}
      bind:value={draft.fields}
      rows={5}
    />
  </Advanced>
</div>

<FormField label="API-key grants (UUIDs, one per line)" error={errors.grants} full>
  {#snippet control(attributes)}
    <EntityPicker
      {...attributes}
      multiple
      delimiter="newline"
      source={apiKeyOptions}
      emptyLabel="Choose API keys"
      bind:value={draft.grants}
    />
  {/snippet}
</FormField>
<p class="section-help">Active project keys only; empty grants no access.</p>
<CheckField label="Enable queries" bind:checked={draft.enabled} />
