<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { listRoutes } from '#lib/domain/routes/api.js';
  import type { RouteDraftEditorState } from '#lib/features/routes/drafts/routeDraftEditor.svelte.js';
  import { PROMPT_CACHE_POSITIONS, RESPONSE_CACHE_OPERATIONS } from '#lib/management/enums.js';
  import type { components } from '#lib/management/schema.js';
  import { errorMessage } from '#lib/management/http.js';
  import { cacheStatistics, purgeCache } from './api';

  type CachePolicy = components['schemas']['ResponseCachePolicy'];
  type PromptPolicy = components['schemas']['PromptCachePolicy'];
  type CacheMode = CachePolicy['mode'];
  const modeLabels: Record<CacheMode, string> = { exact: 'Exact match', semantic: 'Semantic match' };
  const scopeLabels: Record<NonNullable<CachePolicy['scope']>, string> = {
    key: 'This API key',
    project: 'Keys in this project',
    route: 'Keys using this route'
  };
  const streamingLabels: Record<NonNullable<CachePolicy['streaming']>, string> = {
    replay: 'Replay original events',
    bypass: 'Bypass cache'
  };
  const ttlLabels: Record<NonNullable<PromptPolicy['ttl']>, string> = { '5m': '5 minutes', '1h': '1 hour' };
  const keySourceLabels: Record<NonNullable<PromptPolicy['key_source']>, string> = {
    key: 'API key',
    session: 'Session label within the API key'
  };
  let { editor }: { editor: RouteDraftEditorState } = $props();
  const locked = $derived(!editor.canManage || Boolean(editor.busy));
  let status = $state<components['schemas']['CacheStatistics'] | null>(null);
  const purgeAction = useAction();
  const refreshAction = useAction();
  const refreshing = $derived(refreshAction.busy);
  const problem = $derived(purgeAction.error || refreshAction.error);

  function setMode(mode: string) {
    editor.behavior.cache =
      mode === 'off'
        ? null
        : {
            ...editor.behavior.cache,
            mode: mode as CacheMode,
            scope: editor.behavior.cache?.scope ?? 'key',
            ttl_seconds: editor.behavior.cache?.ttl_seconds ?? 3600,
            max_entry_bytes: editor.behavior.cache?.max_entry_bytes ?? 1048576,
            operations: mode === 'semantic' ? ['generation'] : [...RESPONSE_CACHE_OPERATIONS],
            streaming: 'replay',
            count_hits_against: ['requests'],
            ...(mode === 'semantic'
              ? {
                  embedding_route: '',
                  similarity_threshold: 0.95,
                  max_candidates: 5,
                  allow_unsealed_vectors: false,
                  allow_multiturn: false
                }
              : { embedding_route: undefined, allow_unsealed_vectors: undefined, allow_multiturn: undefined })
          };
    editor.touch();
  }
  function toggleCount(kind: 'tokens' | 'budgets', enabled: boolean) {
    const policy = editor.behavior.cache;
    if (!policy) return;
    const counts = policy.count_hits_against ?? ['requests'];
    policy.count_hits_against = enabled ? [...new Set([...counts, kind])] : counts.filter((item) => item !== kind);
    editor.touch();
  }
  async function refresh() {
    purgeAction.dismiss();
    await refreshAction.run(
      () => cacheStatistics(editor.slug),
      (value) => {
        status = value;
      },
      { key: 'refresh', failure: (error) => errorMessage(error) }
    );
  }
  async function purge() {
    refreshAction.dismiss();
    await purgeAction.run(
      async () => {
        const routes = await listRoutes();
        const route = routes.find((item) => item.slug === editor.slug && (item.project_id ?? '') === editor.projectId);
        if (!route) return null;
        await purgeCache({ route_id: route.id });
        return cacheStatistics(editor.slug);
      },
      (statistics) => {
        if (!statistics) {
          purgeAction.check(formProblem('Publish this route before purging its cache.'));
          return;
        }
        notify('Cached responses for this route were invalidated.');
        status = statistics;
      },
      { failure: (error) => errorMessage(error) }
    );
  }
</script>

<section class="card stack-card" aria-labelledby="cache-heading">
  <h2 id="cache-heading">Response caching</h2>
  <p class="section-help">
    Cache entries are encrypted and expire automatically. Requests still pass authorization, admission and input
    guardrails.
  </p>
  <fieldset disabled={locked}>
    <legend>Cache policy</legend>
    <SelectField
      label="Response cache"
      value={editor.behavior.cache?.mode ?? 'off'}
      onchange={(event) => setMode(event.currentTarget.value)}
      options={[
        { value: 'off', label: 'Disabled' },
        ...Object.entries(modeLabels).map(([value, label]) => ({ value, label }))
      ]}
    />
    {#if editor.behavior.cache}
      <div class="form-grid">
        <SelectField
          label="Sharing scope"
          bind:value={editor.behavior.cache.scope}
          onchange={editor.touch}
          options={scopeLabels}
        />
        <InputField
          label="Lifetime (seconds)"
          type="number"
          min="1"
          max="604800"
          bind:value={editor.behavior.cache.ttl_seconds}
          oninput={editor.touch}
        />
        <InputField
          label="Maximum entry size (bytes)"
          type="number"
          min="1"
          max="16777216"
          bind:value={editor.behavior.cache.max_entry_bytes}
          oninput={editor.touch}
        />
        <SelectField
          label="Streaming responses"
          bind:value={editor.behavior.cache.streaming}
          onchange={editor.touch}
          options={streamingLabels}
        />
      </div>
      {#if editor.behavior.cache.scope !== 'key'}<p class="section-help">
          This scope explicitly permits responses to be reused by other authorized API keys in the same project.
        </p>{/if}
      <p>Hits count against request limits.</p>
      <CheckField
        label="Also count cached tokens against token limits"
        checked={editor.behavior.cache.count_hits_against?.includes('tokens')}
        onchange={(event) => toggleCount('tokens', event.currentTarget.checked)}
      />
      <CheckField
        label="Also debit budgets at the current equivalent cost"
        checked={editor.behavior.cache.count_hits_against?.includes('budgets')}
        onchange={(event) => toggleCount('budgets', event.currentTarget.checked)}
      />
      {#if editor.behavior.cache.mode === 'semantic'}
        <p class="section-help">
          Semantic matching may reuse a response to a similar question. A transformed route is required. Embedding calls
          are billed normally.
        </p>
        <div class="form-grid">
          <InputField
            label="Embedding route"
            bind:value={editor.behavior.cache.embedding_route}
            oninput={editor.touch}
          />
          <InputField
            label="Minimum similarity"
            type="number"
            min="0.01"
            max="1"
            step="0.01"
            bind:value={editor.behavior.cache.similarity_threshold}
            oninput={editor.touch}
          />
          <InputField
            label="Maximum candidates"
            type="number"
            min="1"
            max="32"
            bind:value={editor.behavior.cache.max_candidates}
            oninput={editor.touch}
          />
        </div>
        <CheckField
          label="I acknowledge that content-derived vectors are stored unencrypted in the search index."
          checked={editor.behavior.cache.allow_unsealed_vectors ?? false}
          onchange={(event) => {
            if (editor.behavior.cache) editor.behavior.cache.allow_unsealed_vectors = event.currentTarget.checked;
            editor.touch();
          }}
        />
        <CheckField
          label="Allow matching the final question within an otherwise identical conversation"
          checked={editor.behavior.cache.allow_multiturn ?? false}
          onchange={(event) => {
            if (editor.behavior.cache) editor.behavior.cache.allow_multiturn = event.currentTarget.checked;
            editor.touch();
          }}
        />
      {/if}
    {/if}
  </fieldset>
  <fieldset disabled={locked}>
    <legend>Provider prompt caching</legend>
    <CheckField
      label="Insert omitted provider cache controls"
      checked={Boolean(editor.behavior.prompt_cache)}
      onchange={(event) => {
        editor.behavior.prompt_cache = event.currentTarget.checked
          ? { ttl: '5m', positions: [...PROMPT_CACHE_POSITIONS], key_source: 'key' }
          : null;
        editor.touch();
      }}
    />
    {#if editor.behavior.prompt_cache}
      <p class="section-help">Available on transformed routes. Existing caller controls are preserved.</p>
      <div class="form-grid">
        <SelectField
          label="Anthropic cache lifetime"
          bind:value={editor.behavior.prompt_cache.ttl}
          onchange={editor.touch}
          options={ttlLabels}
        />
        <SelectField
          label="OpenAI cache identity"
          bind:value={editor.behavior.prompt_cache.key_source}
          onchange={editor.touch}
          options={keySourceLabels}
        />
        {#if editor.behavior.prompt_cache.key_source === 'session'}<InputField
            label="Session attribution label"
            bind:value={editor.behavior.prompt_cache.session_label}
            oninput={editor.touch}
          />{/if}
      </div>
    {/if}
  </fieldset>
  <div class="form-actions">
    <Button busy={refreshing} disabled={purgeAction.busy} onclick={refresh}>Refresh cache statistics</Button>
    <Button busy={purgeAction.busy} disabled={locked || editor.isNew} onclick={purge}>Purge cached responses</Button>
  </div>
  {#if status}<p role="status">
      Last 30 days: {status.hits} hits · {status.misses} misses · {status.bypasses}
      bypasses. {status.configured ? 'Cache connection configured.' : 'Cache connection is not configured.'}
    </p>
    {#each status.avoided_costs as cost (cost.currency)}<p>
        Avoided provider cost: {cost.amount}
        {cost.currency}
      </p>{/each}{/if}

  <FormErrorSummary message={problem} />
</section>

<style>
  fieldset {
    display: grid;
    gap: 0.75rem;
  }
  legend {
    margin-bottom: 0.375rem;
    font-weight: 600;
  }
</style>
