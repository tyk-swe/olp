<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import KeyValueField from '#lib/components/KeyValueField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { stateTitle } from '#lib/format.js';
  import type { ActiveRoute } from '#lib/domain/routes/api.js';
  import type { NativeEndpoint } from './nativeLifecycle';

  let {
    endpoint,
    eligibleRoutes,
    routesPending,
    routesError,
    onReloadRoutes,
    requiresRoute,
    writesBody,
    supportsMultipart,
    requiresMultipart,
    multipart,
    apiKeyMissing,
    filePickerKey,
    route = $bindable(),
    parents = $bindable(),
    id = $bindable(),
    query = $bindable(),
    body = $bindable(),
    upload = $bindable(),
    files = $bindable()
  }: {
    endpoint: NativeEndpoint;
    eligibleRoutes: ActiveRoute[];
    routesPending: boolean;
    routesError: string | null;
    onReloadRoutes: () => void;
    requiresRoute: boolean;
    writesBody: boolean;
    supportsMultipart: boolean;
    requiresMultipart: boolean;
    multipart: boolean;
    apiKeyMissing: boolean;
    filePickerKey: number;
    route: string;
    parents: string[];
    id: string;
    query: string;
    body: string;
    upload: boolean;
    files: File[];
  } = $props();

  const hasIdField = $derived(endpoint.pattern.includes('{id}'));

  function submitLabel(action: string) {
    if (action === 'content') return 'Fetch file content';
    return `${stateTitle(action)} resource`;
  }
</script>

<code class="endpoint">{endpoint.method} {endpoint.pattern}</code>
{#if requiresRoute || endpoint.action === 'list'}
  <SelectField
    label={`Published route${requiresRoute ? '' : ' (optional)'}`}
    placeholder={requiresRoute ? 'Choose a route' : 'All routes allowed by the key'}
    options={eligibleRoutes.map((item) => ({ value: item.slug, label: item.slug }))}
    required={requiresRoute}
    disabled={routesPending}
    bind:value={route}
  />
  {#if routesError}
    <Callout tone="danger">
      {routesError}
      {#snippet actions()}<Button small onclick={onReloadRoutes}>Reload routes</Button>{/snippet}
    </Callout>
  {/if}
{/if}
{#if endpoint.ancestors.length || hasIdField}
  <div class="resource-fields">
    {#each endpoint.ancestors as kind, index (index)}<InputField
        label={`${kind.replaceAll('_', ' ')} parent ID`}
        class="mono"
        bind:value={parents[index]}
        placeholder={`${kind}_…`}
        required
      />{/each}
    {#if hasIdField}<InputField
        label={`${endpoint.kind.replaceAll('_', ' ')} ID`}
        class="mono"
        bind:value={id}
        placeholder={`${endpoint.kind}_…`}
        required
      />{/if}
  </div>
{/if}
<KeyValueField
  label="Query parameters"
  jsonLabel="Query parameters (JSON)"
  hint="Use native pagination and gateway cursors. Cache TTL updates accept updateMask."
  keyPlaceholder="limit"
  valuePlaceholder="20"
  template={'{\n  "limit": "20"\n}'}
  jsonPlaceholder={'{"limit":"20","after":"gateway cursor"}'}
  bind:value={query}
/>
{#if writesBody}
  {#if supportsMultipart && !requiresMultipart}<CheckField
      label="Upload a file instead of referencing an existing file"
      bind:checked={upload}
      onchange={(event) => {
        if (endpoint.kind === 'container_file' && event.currentTarget.checked) {
          body = '{}';
        }
      }}
    />{/if}
  {#if multipart}
    {#if endpoint.kind !== 'container_file'}
      <KeyValueField
        label="Multipart text fields"
        jsonLabel="Multipart text fields (JSON)"
        hint="Use native provider fields and gateway resource IDs."
        keyPlaceholder="display_title"
        valuePlaceholder="Enter value"
        template={'{\n  "display_title": ""\n}'}
        jsonPlaceholder={'{}'}
        bind:value={body}
      />
    {/if}
  {:else}
    <JsonField
      label="Request body (native JSON)"
      rootType="object"
      hint="Use native provider fields and gateway resource IDs."
      template={endpoint.kind === 'container_file' ? '{\n  "file_id": ""\n}' : '{}'}
      bind:value={body}
      rows={7}
      placeholder={endpoint.kind === 'container_file' ? '{"file_id":"gateway file ID"}' : '{}'}
    />
  {/if}
  {#if multipart}
    {#key filePickerKey}<FormField
        label={requiresMultipart ? 'Skill files' : 'Container file'}
        hint="4 MiB total."
        required
      >
        {#snippet control(attributes)}
          <input
            {...attributes}
            type="file"
            multiple={requiresMultipart}
            onchange={(event) => {
              files = Array.from(event.currentTarget.files ?? []);
            }}
          />
        {/snippet}
      </FormField>{/key}
  {/if}
{/if}
{#if endpoint.metered && endpoint.action === 'create'}<p class="section-help">
    May incur provider charges or storage.
  </p>{/if}
<FormActions
  submit={submitLabel(endpoint.action)}
  disabled={apiKeyMissing || (requiresRoute && !route) || (multipart && !files.length)}
/>

<style>
  .resource-fields {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 15rem), 1fr));
    gap: var(--space);
  }

  .endpoint {
    overflow-wrap: anywhere;
  }
</style>
