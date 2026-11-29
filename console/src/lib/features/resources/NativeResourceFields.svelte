<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import FormField from '#lib/components/FormField.svelte';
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
  <FormField
    label={`Published route${requiresRoute ? '' : ' (optional)'}`}
    error={undefined}
  >
    {#snippet control(attributes)}
      <select
        {...attributes}
        bind:value={route}
        required={requiresRoute}
        disabled={routesPending}
      >
        <option value="">
          {requiresRoute ? 'Choose a route' : 'All routes allowed by the key'}
        </option>
        {#each eligibleRoutes as item (item.slug)}<option value={item.slug}>
            {item.slug}
          </option>{/each}
      </select>
    {/snippet}
  </FormField>
  {#if routesError}
    <Callout tone="danger">
      {routesError}
      {#snippet actions()}<button
          class="button button-secondary button-sm"
          type="button"
          onclick={onReloadRoutes}
        >
          Reload routes
        </button>{/snippet}
    </Callout>
  {/if}
{/if}
{#if endpoint.ancestors.length || hasIdField}
  <div class="resource-fields">
    {#each endpoint.ancestors as kind, index (index)}<FormField
        label={`${kind.replaceAll('_', ' ')} parent ID`}
        error={undefined}
      >
        {#snippet control(attributes)}
          <input
            {...attributes}
            class="mono"
            bind:value={parents[index]}
            placeholder={`${kind}_…`}
            required
          />
        {/snippet}
      </FormField>{/each}
    {#if hasIdField}<FormField
        label={`${endpoint.kind.replaceAll('_', ' ')} ID`}
        error={undefined}
      >
        {#snippet control(attributes)}
          <input
            {...attributes}
            class="mono"
            bind:value={id}
            placeholder={`${endpoint.kind}_…`}
            required
          />
        {/snippet}
      </FormField>{/if}
  </div>
{/if}
<FormField
  label="Query parameters (JSON string values)"
  hint="Use native pagination controls and gateway cursors returned by the selected endpoint. Cache TTL updates can include updateMask."
  error={undefined}
>
  {#snippet control(attributes)}
    <textarea
      {...attributes}
      class="mono"
      bind:value={query}
      rows="3"
      spellcheck="false"
      placeholder={'{"limit":"20","after":"gateway cursor"}'}></textarea>
  {/snippet}
</FormField>
{#if writesBody}
  {#if supportsMultipart && !requiresMultipart}<label class="check-field">
      <input type="checkbox" bind:checked={upload} />Upload a file instead of
      referencing an existing file
    </label>{/if}
  <FormField
    label={multipart
      ? 'Multipart text fields (JSON string values)'
      : 'Request body (native JSON)'}
    hint="Use gateway IDs for resource references. Match the native request fields of the selected provider."
    error={undefined}
  >
    {#snippet control(attributes)}
      <textarea
        {...attributes}
        class="mono"
        bind:value={body}
        rows="7"
        spellcheck="false"
        placeholder={endpoint.kind === 'container_file' && !multipart
          ? '{"file_id":"gateway file ID"}'
          : '{}'}></textarea>
    {/snippet}
  </FormField>
  {#if multipart}
    {#key filePickerKey}<FormField
        label={requiresMultipart ? 'Skill files' : 'Container file'}
        hint="Uploads are limited to 4 MiB total. Container uploads require an empty JSON object above."
        error={undefined}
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
    This action can start paid provider work or retained storage. Applicable
    prices and budget restrictions are checked before dispatch.
  </p>{/if}
<div class="form-actions">
  <button
    class="button button-primary"
    type="submit"
    disabled={apiKeyMissing ||
      (requiresRoute && !route) ||
      (multipart && !files.length)}
  >
    {submitLabel(endpoint.action)}
  </button>
</div>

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
