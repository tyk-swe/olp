<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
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
<TextareaField
  label="Query parameters (JSON string values)"
  hint="Use native pagination controls and gateway cursors returned by the selected endpoint. Cache TTL updates can include updateMask."
  class="mono"
  bind:value={query}
  rows={3}
  spellcheck="false"
  placeholder={'{"limit":"20","after":"gateway cursor"}'}
/>
{#if writesBody}
  {#if supportsMultipart && !requiresMultipart}<CheckField
      label="Upload a file instead of referencing an existing file"
      bind:checked={upload}
    />{/if}
  <TextareaField
    label={multipart ? 'Multipart text fields (JSON string values)' : 'Request body (native JSON)'}
    hint="Use gateway IDs for resource references. Match the native request fields of the selected provider."
    class="mono"
    bind:value={body}
    rows={7}
    spellcheck="false"
    placeholder={endpoint.kind === 'container_file' && !multipart ? '{"file_id":"gateway file ID"}' : '{}'}
  />
  {#if multipart}
    {#key filePickerKey}<FormField
        label={requiresMultipart ? 'Skill files' : 'Container file'}
        hint="Uploads are limited to 4 MiB total. Container uploads require an empty JSON object above."
      >
        {#snippet control(attributes)}
          <input
            {...attributes}
            type="file"
            multiple={requiresMultipart}
            onchange={(event) => {
              files = Array.from(event.currentTarget.files ?? []);
            }}
            required
          />
        {/snippet}
      </FormField>{/key}
  {/if}
{/if}
{#if endpoint.metered && endpoint.action === 'create'}<p class="section-help">
    This action can start paid provider work or retained storage. Applicable prices and budget restrictions are checked
    before dispatch.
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
