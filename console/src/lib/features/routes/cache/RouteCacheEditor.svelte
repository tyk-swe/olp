<script lang="ts">
  import { useAction } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import { readResult } from '#lib/editing/result.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { listRoutes } from '#lib/domain/routes/api.js';
  import type { RouteDraftEditorState } from '../routeDraftEditor.svelte.js';
  import {
    PROMPT_CACHE_POSITIONS,
    RESPONSE_CACHE_OPERATIONS
  } from '#lib/management/enums.js';
  import type { components } from '#lib/management/schema.js';
  import { errorMessage } from '#lib/management/http.js';
  import { cacheStatistics, purgeCache } from './api';

  type CachePolicy = components['schemas']['ResponseCachePolicy'];
  type PromptPolicy = components['schemas']['PromptCachePolicy'];
  type CacheMode = CachePolicy['mode'];
  const modeLabels: Record<CacheMode, string> = {
    exact: 'Exact match',
    semantic: 'Semantic match'
  };
  const scopeLabels: Record<NonNullable<CachePolicy['scope']>, string> = {
    key: 'This API key',
    project: 'Keys in this project',
    route: 'Keys using this route'
  };
  const streamingLabels: Record<
    NonNullable<CachePolicy['streaming']>,
    string
  > = { replay: 'Replay original events', bypass: 'Bypass cache' };
  const ttlLabels: Record<NonNullable<PromptPolicy['ttl']>, string> = {
    '5m': '5 minutes',
    '1h': '1 hour'
  };
  const keySourceLabels: Record<
    NonNullable<PromptPolicy['key_source']>,
    string
  > = { key: 'API key', session: 'Session label within the API key' };
  let { editor }: { editor: RouteDraftEditorState } = $props();
  const locked = $derived(!editor.canManage || Boolean(editor.busy));
  let status = $state<components['schemas']['CacheStatistics'] | null>(null);
  const purgeAction = useAction();
  let refreshing = $state(false);
  let problem = $state('');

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
            operations:
              mode === 'semantic'
                ? ['generation']
                : [...RESPONSE_CACHE_OPERATIONS],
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
              : {
                  embedding_route: undefined,
                  allow_unsealed_vectors: undefined,
                  allow_multiturn: undefined
                })
          };
    editor.touch();
  }
  function toggleCount(kind: 'tokens' | 'budgets', enabled: boolean) {
    const policy = editor.behavior.cache;
    if (!policy) return;
    const counts = policy.count_hits_against ?? ['requests'];
    policy.count_hits_against = enabled
      ? [...new Set([...counts, kind])]
      : counts.filter((item) => item !== kind);
    editor.touch();
  }
  async function refresh() {
    refreshing = true;
    problem = '';
    const result = await readResult(() => cacheStatistics(editor.slug));
    refreshing = false;
    if (!result.ok) problem = errorMessage(result.error);
    else status = result.value;
  }
  async function purge() {
    problem = '';
    await purgeAction.run(
      async () => {
        const routes = await listRoutes();
        const route = routes.find(
          (item) =>
            item.slug === editor.slug &&
            (item.project_id ?? '') === editor.projectId
        );
        if (!route) return null;
        await purgeCache({ route_id: route.id });
        return cacheStatistics(editor.slug);
      },
      (statistics, current) => {
        if (!current()) return;
        if (!statistics) {
          purgeAction.check(
            formProblem('Publish this route before purging its cache.')
          );
          return;
        }
        notify('Cached responses for this route were invalidated.');
        status = statistics;
      },
      { failure: (error) => errorMessage(error) }
    );
    problem = purgeAction.error;
  }
</script>

<section class="card stack-card" aria-labelledby="cache-heading">
  <h2 id="cache-heading">Response caching</h2>
  <p class="section-help">
    Cache entries are encrypted and expire automatically. Requests still pass
    authorization, admission and input guardrails.
  </p>
  <fieldset disabled={locked}>
    <legend>Cache policy</legend>
    <div class="form-field">
      <label for="cache-mode">Response cache</label>
      <select
        id="cache-mode"
        value={editor.behavior.cache?.mode ?? 'off'}
        onchange={(event) => setMode(event.currentTarget.value)}
      >
        <option value="off">Disabled</option>
        {#each Object.entries(modeLabels) as [value, label] (value)}
          <option {value}>{label}</option>
        {/each}
      </select>
    </div>
    {#if editor.behavior.cache}
      <div class="form-grid">
        <div class="form-field">
          <label for="cache-scope">Sharing scope</label><select
            id="cache-scope"
            bind:value={editor.behavior.cache.scope}
            onchange={editor.touch}
          >
            {#each Object.entries(scopeLabels) as [value, label] (value)}
              <option {value}>{label}</option>
            {/each}
          </select>
        </div>
        <div class="form-field">
          <label for="cache-ttl">Lifetime (seconds)</label><input
            id="cache-ttl"
            type="number"
            min="1"
            max="604800"
            bind:value={editor.behavior.cache.ttl_seconds}
            oninput={editor.touch}
          />
        </div>
        <div class="form-field">
          <label for="cache-bytes">Maximum entry size (bytes)</label><input
            id="cache-bytes"
            type="number"
            min="1"
            max="16777216"
            bind:value={editor.behavior.cache.max_entry_bytes}
            oninput={editor.touch}
          />
        </div>
        <div class="form-field">
          <label for="cache-streaming">Streaming responses</label><select
            id="cache-streaming"
            bind:value={editor.behavior.cache.streaming}
            onchange={editor.touch}
          >
            {#each Object.entries(streamingLabels) as [value, label] (value)}
              <option {value}>{label}</option>
            {/each}
          </select>
        </div>
      </div>
      {#if editor.behavior.cache.scope !== 'key'}<p class="section-help">
          This scope explicitly permits responses to be reused by other
          authorized API keys in the same project.
        </p>{/if}
      <p>Hits count against request limits.</p>
      <label class="check-field">
        <input
          type="checkbox"
          checked={editor.behavior.cache.count_hits_against?.includes('tokens')}
          onchange={(event) =>
            toggleCount('tokens', event.currentTarget.checked)}
        /> Also count cached tokens against token limits
      </label>
      <label class="check-field">
        <input
          type="checkbox"
          checked={editor.behavior.cache.count_hits_against?.includes(
            'budgets'
          )}
          onchange={(event) =>
            toggleCount('budgets', event.currentTarget.checked)}
        /> Also debit budgets at the current equivalent cost
      </label>
      {#if editor.behavior.cache.mode === 'semantic'}
        <p class="section-help">
          Semantic matching may reuse a response to a similar question. A
          transformed route is required. Embedding calls are billed normally.
        </p>
        <div class="form-grid">
          <div class="form-field">
            <label for="cache-embedding">Embedding route</label><input
              id="cache-embedding"
              bind:value={editor.behavior.cache.embedding_route}
              oninput={editor.touch}
            />
          </div>
          <div class="form-field">
            <label for="cache-similarity">Minimum similarity</label><input
              id="cache-similarity"
              type="number"
              min="0.01"
              max="1"
              step="0.01"
              bind:value={editor.behavior.cache.similarity_threshold}
              oninput={editor.touch}
            />
          </div>
          <div class="form-field">
            <label for="cache-candidates">Maximum candidates</label><input
              id="cache-candidates"
              type="number"
              min="1"
              max="32"
              bind:value={editor.behavior.cache.max_candidates}
              oninput={editor.touch}
            />
          </div>
        </div>
        <label class="check-field">
          <input
            type="checkbox"
            bind:checked={editor.behavior.cache.allow_unsealed_vectors}
            onchange={editor.touch}
          /> I acknowledge that content-derived vectors are stored unencrypted in
          the search index.
        </label>
        <label class="check-field">
          <input
            type="checkbox"
            bind:checked={editor.behavior.cache.allow_multiturn}
            onchange={editor.touch}
          /> Allow matching the final question within an otherwise identical conversation
        </label>
      {/if}
    {/if}
  </fieldset>
  <fieldset disabled={locked}>
    <legend>Provider prompt caching</legend>
    <label class="check-field">
      <input
        type="checkbox"
        checked={Boolean(editor.behavior.prompt_cache)}
        onchange={(event) => {
          editor.behavior.prompt_cache = event.currentTarget.checked
            ? {
                ttl: '5m',
                positions: [...PROMPT_CACHE_POSITIONS],
                key_source: 'key'
              }
            : null;
          editor.touch();
        }}
      /> Insert omitted provider cache controls
    </label>
    {#if editor.behavior.prompt_cache}
      <p class="section-help">
        Available on transformed routes. Existing caller controls are preserved.
      </p>
      <div class="form-grid">
        <div class="form-field">
          <label for="prompt-cache-ttl">Anthropic cache lifetime</label><select
            id="prompt-cache-ttl"
            bind:value={editor.behavior.prompt_cache.ttl}
            onchange={editor.touch}
          >
            {#each Object.entries(ttlLabels) as [value, label] (value)}
              <option {value}>{label}</option>
            {/each}
          </select>
        </div>
        <div class="form-field">
          <label for="prompt-cache-source">OpenAI cache identity</label><select
            id="prompt-cache-source"
            bind:value={editor.behavior.prompt_cache.key_source}
            onchange={editor.touch}
          >
            {#each Object.entries(keySourceLabels) as [value, label] (value)}
              <option {value}>{label}</option>
            {/each}
          </select>
        </div>
        {#if editor.behavior.prompt_cache.key_source === 'session'}<div
            class="form-field"
          >
            <label for="prompt-cache-session">
              Session attribution label
            </label><input
              id="prompt-cache-session"
              bind:value={editor.behavior.prompt_cache.session_label}
              oninput={editor.touch}
            />
          </div>{/if}
      </div>
    {/if}
  </fieldset>
  <div class="form-actions">
    <button
      type="button"
      class="button button-secondary"
      disabled={refreshing || purgeAction.busy}
      aria-busy={refreshing || undefined}
      onclick={refresh}
    >
      Refresh cache statistics
    </button><button
      type="button"
      class="button button-secondary"
      disabled={locked || purgeAction.busy || editor.isNew}
      aria-busy={purgeAction.busy || undefined}
      onclick={purge}
    >
      Purge cached responses
    </button>
  </div>
  {#if status}<p role="status">
      Last 30 days: {status.hits} hits · {status.misses} misses · {status.bypasses}
      bypasses. {status.configured
        ? 'Cache connection configured.'
        : 'Cache connection is not configured.'}
    </p>
    {#each status.avoided_costs as cost (cost.currency)}<p>
        Avoided provider cost: {cost.amount}
        {cost.currency}
      </p>{/each}{/if}

  {#if problem}<p class="inline-problem" role="alert">{problem}</p>{/if}
</section>

<style>
  fieldset {
    display: grid;
    min-width: 0;
    gap: 0.75rem;
    margin: 0;
    padding: 0;
  }
  legend {
    margin-bottom: 0.375rem;
    font-weight: 600;
  }
</style>
