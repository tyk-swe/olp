<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import { routeQueries, selectActiveRoutes } from '#lib/domain/routes/api.js';
  import type { RouteDraftEditorState } from './routeDraftEditor.svelte.js';
  import { fallbackConditions, retryClasses, type FallbackCondition, type RetryClass } from './routeBehavior.js';
  import {
    emptySelectorRow,
    readSelectorRows,
    ROUTE_SELECTORS_TEMPLATE,
    serializeSelectorRows,
    type EditableAttributionEntry,
    type EditableSelectorRow,
    type SelectorTriState
  } from './routeSelectors.js';
  import type { components } from '#lib/management/schema.js';
  const affinityLabels: Record<components['schemas']['RouteAffinity']['source'], string> = {
    cache_key: 'Prompt cache key',
    label: 'Attribution label'
  };
  let { editor }: { editor: RouteDraftEditorState } = $props();
  const locked = $derived(!editor.canManage || Boolean(editor.busy));
  const selectorProblem = $derived(typeof editor.selectors === 'string' ? editor.selectors : '');
  const activeRoutes = createQuery(() => ({ ...routeQueries.all(), select: selectActiveRoutes }));
  const fallbackSuggestions = $derived([
    ...new Set((activeRoutes.data ?? []).map((route) => route.slug).filter((slug) => slug !== editor.slug.trim()))
  ]);
  let selectorRows = $state<EditableSelectorRow[] | null>([]);
  let lastSyncedSelectorsText: string | null = null;
  const selectorsJsonInvalid = $derived(Boolean(editor.selectorsText.trim()) && selectorRows === null);
  const triStateOptions = [
    { value: '', label: 'Any' },
    { value: 'true', label: 'Required' },
    { value: 'false', label: 'Excluded' }
  ] as const;

  let fallbacksFieldsetEl = $state<HTMLFieldSetElement>();
  let selectorsFieldsetEl = $state<HTMLFieldSetElement>();

  $effect(() => {
    if (editor.selectorsText !== lastSyncedSelectorsText) {
      lastSyncedSelectorsText = editor.selectorsText;
      selectorRows = readSelectorRows(editor.selectorsText);
    }
  });

  function updateSelectorRows(next: EditableSelectorRow[]) {
    selectorRows = next;
    const serialized = serializeSelectorRows(next);
    lastSyncedSelectorsText = serialized;
    editor.selectorsText = serialized;
    editor.touch();
  }

  function addSelector() {
    const current = selectorRows ?? [];
    updateSelectorRows([...current, emptySelectorRow(current.length)]);
  }

  function updateSelectorRow(index: number, patch: Partial<EditableSelectorRow>) {
    if (!selectorRows) return;
    updateSelectorRows(selectorRows.map((row, idx) => (idx === index ? { ...row, ...patch } : row)));
  }

  function addAttributionEntry(selectorIndex: number) {
    if (!selectorRows) return;
    const row = selectorRows[selectorIndex];
    if (!row) return;
    updateSelectorRow(selectorIndex, { attribution: [...row.attribution, { key: '', values: '' }] });
  }

  function updateAttributionEntry(selectorIndex: number, entryIndex: number, patch: Partial<EditableAttributionEntry>) {
    if (!selectorRows) return;
    const row = selectorRows[selectorIndex];
    if (!row) return;
    updateSelectorRow(selectorIndex, {
      attribution: row.attribution.map((entry, idx) => (idx === entryIndex ? { ...entry, ...patch } : entry))
    });
  }

  function removeAttributionEntry(selectorIndex: number, entryIndex: number, origin?: Element | null) {
    if (!selectorRows) return;
    const row = selectorRows[selectorIndex];
    if (!row) return;
    updateSelectorRow(selectorIndex, { attribution: row.attribution.filter((_, idx) => idx !== entryIndex) });
    void focusAfterRemoval({
      index: entryIndex,
      origin,
      getItems: () =>
        selectorsFieldsetEl?.querySelectorAll<HTMLButtonElement>(
          `[data-selector-index="${selectorIndex}"] [data-attribution-remove]`
        ),
      fallback: () =>
        selectorsFieldsetEl?.querySelector<HTMLButtonElement>(
          `[data-selector-index="${selectorIndex}"] [data-add-attribution]`
        )
    });
  }

  function removeSelector(index: number, origin?: Element | null) {
    if (!selectorRows) return;
    updateSelectorRows(selectorRows.filter((_, idx) => idx !== index));
    void focusAfterRemoval({
      index,
      origin,
      getItems: () => selectorsFieldsetEl?.querySelectorAll<HTMLButtonElement>('[data-selector-remove]'),
      fallback: () => selectorsFieldsetEl?.querySelector<HTMLButtonElement>('[data-add-selector]')
    });
  }

  function addFallback() {
    editor.behavior.fallbacks.push({ route: '', on: ['exhausted'] });
    editor.touch();
  }
  function removeFallback(index: number, origin?: Element | null) {
    editor.behavior.fallbacks.splice(index, 1);
    editor.touch();
    void focusAfterRemoval({
      index,
      origin,
      getItems: () => fallbacksFieldsetEl?.querySelectorAll<HTMLButtonElement>('[data-fallback-remove]'),
      fallback: () => fallbacksFieldsetEl?.querySelector<HTMLButtonElement>('[data-add-fallback]')
    });
  }
  function toggleCondition(index: number, condition: FallbackCondition) {
    const on = editor.behavior.fallbacks[index].on;
    const at = on.indexOf(condition);
    if (at < 0) on.push(condition);
    else on.splice(at, 1);
    editor.touch();
  }
  function toggleRetry(kind: RetryClass, enabled: boolean) {
    if (enabled)
      editor.behavior.retry[kind] = {
        max_retries: 1,
        base_backoff_ms: 200,
        max_backoff_ms: 2000,
        respect_retry_after: true
      };
    else delete editor.behavior.retry[kind];
    editor.touch();
  }
  function setAffinity(source: string) {
    editor.behavior.affinity =
      source === 'label' ? { source: 'label', label: '' } : source === 'cache_key' ? { source: 'cache_key' } : null;
    editor.touch();
  }
  function setCap(field: 'daily_cost_limit' | 'monthly_cost_limit', value: string) {
    const budget = editor.behavior.budget ?? { daily_cost_limit: null, monthly_cost_limit: null };
    budget[field] = value.trim() || null;
    editor.behavior.budget = budget.daily_cost_limit || budget.monthly_cost_limit ? budget : null;
    editor.touch();
  }
</script>

<section class="card stack-card" aria-labelledby="route-limits-heading">
  <h2 id="route-limits-heading">Billing and request limits</h2>
  <fieldset disabled={locked}>
    <legend>Caller-paid usage</legend>
    <CheckField
      label="Exempt caller-paid attempts from cost budgets"
      checked={editor.behavior.caller_cost_exempt ?? false}
      onchange={(event) => {
        editor.behavior.caller_cost_exempt = event.currentTarget.checked;
        editor.touch();
      }}
    />
  </fieldset>
  <fieldset disabled={locked}>
    <legend>Provider-fetched documents</legend>
    <CheckField
      label="Allow the provider to fetch https document URLs named by callers"
      checked={editor.behavior.provider_fetched_documents ?? false}
      onchange={(event) => {
        editor.behavior.provider_fetched_documents = event.currentTarget.checked;
        editor.touch();
      }}
    />
  </fieldset>
  <fieldset disabled={locked}>
    <legend>Request size</legend>
    <InputField
      label="Maximum request body (bytes)"
      hint="Empty inherits installation limit."
      type="number"
      min="1"
      max="1073741824"
      step="1"
      placeholder="Installation limit"
      value={editor.behavior.max_body_bytes ?? ''}
      oninput={(event) => {
        editor.behavior.max_body_bytes = event.currentTarget.value === '' ? null : Number(event.currentTarget.value);
        editor.touch();
      }}
    />
  </fieldset>
</section>

<section class="card stack-card" aria-labelledby="resilience-heading">
  <h2 id="resilience-heading">Fallbacks, selectors and retries</h2>

  <fieldset bind:this={fallbacksFieldsetEl}>
    <legend>Fallback routes</legend>
    {#each editor.behavior.fallbacks as fallback, index (index)}
      <div class="fallback">
        <InputField
          label="Route slug"
          list="fallback-route-suggestions"
          autocomplete="off"
          bind:value={fallback.route}
          oninput={editor.touch}
          disabled={locked}
        />
        <div class="conditions" role="group" aria-label={`Conditions for fallback ${index + 1}`}>
          {#each fallbackConditions as [condition, label] (condition)}
            <CheckField
              {label}
              checked={fallback.on.includes(condition)}
              onchange={() => toggleCondition(index, condition)}
              disabled={locked}
            />
          {/each}
        </div>
        <Button
          variant="quiet"
          small
          data-fallback-remove
          aria-label={`Remove fallback ${index + 1}`}
          onclick={(event) => removeFallback(index, event.currentTarget)}
          disabled={locked}
        >
          Remove
        </Button>
      </div>
    {/each}
    <Button
      class="self-start"
      data-add-fallback
      onclick={addFallback}
      disabled={locked || editor.behavior.fallbacks.length >= 4}
    >
      Add fallback
    </Button>
    <datalist id="fallback-route-suggestions">
      {#each fallbackSuggestions as slug (slug)}
        <option value={slug}></option>
      {/each}
    </datalist>
  </fieldset>

  <fieldset>
    <legend>Retries on the same target</legend>
    {#each retryClasses as [kind, label] (kind)}
      {@const rule = editor.behavior.retry[kind]}
      <div class="retry">
        <CheckField
          {label}
          checked={Boolean(rule)}
          onchange={(event) => toggleRetry(kind, event.currentTarget.checked)}
          disabled={locked}
        />
        {#if rule}
          <InputField
            label="Retries"
            type="number"
            min="0"
            max="10"
            bind:value={rule.max_retries}
            oninput={editor.touch}
            disabled={locked}
          />
          <InputField
            label="Base backoff (ms)"
            type="number"
            min="0"
            max="60000"
            bind:value={rule.base_backoff_ms}
            oninput={editor.touch}
            disabled={locked}
          />
          <InputField
            label="Maximum backoff (ms)"
            type="number"
            min="0"
            max="60000"
            bind:value={rule.max_backoff_ms}
            oninput={editor.touch}
            disabled={locked}
          />
          <CheckField
            label="Honor Retry-After"
            bind:checked={rule.respect_retry_after}
            onchange={editor.touch}
            disabled={locked}
          />
        {/if}
      </div>
    {/each}
  </fieldset>

  <div class="form-grid">
    <SelectField
      label="Session affinity"
      hint="Keeps a session on the same target for prompt caching."
      value={editor.behavior.affinity?.source ?? ''}
      onchange={(event) => setAffinity(event.currentTarget.value)}
      disabled={locked}
      placeholder="None"
      options={Object.entries(affinityLabels).map(([value, label]) => ({ value, label }))}
    />
    {#if editor.behavior.affinity?.source === 'label'}
      <InputField
        label="Attribution label"
        bind:value={editor.behavior.affinity.label}
        oninput={editor.touch}
        disabled={locked}
      />
    {/if}
    <InputField
      label="Daily spend cap"
      inputmode="decimal"
      placeholder="No cap"
      value={editor.behavior.budget?.daily_cost_limit ?? ''}
      oninput={(event) => setCap('daily_cost_limit', event.currentTarget.value)}
      disabled={locked}
    />
    <InputField
      label="Monthly spend cap"
      inputmode="decimal"
      placeholder="No cap"
      value={editor.behavior.budget?.monthly_cost_limit ?? ''}
      oninput={(event) => setCap('monthly_cost_limit', event.currentTarget.value)}
      disabled={locked}
    />
  </div>

  <fieldset class="selectors" bind:this={selectorsFieldsetEl}>
    <legend>Request selectors</legend>
    {#if selectorsJsonInvalid}
      <p class="selector-hint">Fix the JSON in Edit as JSON to resume editing selectors here.</p>
    {:else if selectorRows && selectorRows.length > 0}
      {#each selectorRows as row, index (index)}
        <div class="selector-card" data-selector-index={index}>
          <div class="selector-grid">
            <InputField
              label="Selector ID"
              class="mono"
              placeholder="short"
              value={row.id}
              disabled={locked}
              oninput={(event) => updateSelectorRow(index, { id: event.currentTarget.value })}
            />
            <InputField
              label="Target route"
              placeholder="Optional route slug"
              value={row.route}
              disabled={locked}
              oninput={(event) => updateSelectorRow(index, { route: event.currentTarget.value })}
            />
            <InputField
              label="Target tags"
              placeholder="small, fast"
              value={row.tags}
              disabled={locked}
              oninput={(event) => updateSelectorRow(index, { tags: event.currentTarget.value })}
            />
            <InputField
              label="Min input tokens"
              type="number"
              min="0"
              step="1"
              placeholder="No minimum"
              value={row.minInputTokens}
              disabled={locked}
              oninput={(event) => updateSelectorRow(index, { minInputTokens: event.currentTarget.value })}
            />
            <InputField
              label="Max input tokens"
              type="number"
              min="0"
              step="1"
              placeholder="No maximum"
              value={row.maxInputTokens}
              disabled={locked}
              oninput={(event) => updateSelectorRow(index, { maxInputTokens: event.currentTarget.value })}
            />
            <SelectField
              label="Streaming"
              options={triStateOptions}
              value={row.streaming}
              disabled={locked}
              onchange={(event) =>
                updateSelectorRow(index, { streaming: event.currentTarget.value as SelectorTriState })}
            />
            <SelectField
              label="Tools"
              options={triStateOptions}
              value={row.tools}
              disabled={locked}
              onchange={(event) => updateSelectorRow(index, { tools: event.currentTarget.value as SelectorTriState })}
            />
            <SelectField
              label="Structured output"
              options={triStateOptions}
              value={row.structuredOutput}
              disabled={locked}
              onchange={(event) =>
                updateSelectorRow(index, { structuredOutput: event.currentTarget.value as SelectorTriState })}
            />
          </div>
          <div class="selector-attribution">
            <div class="selector-attribution-header">
              <span class="selector-attribution-title">Attribution labels</span>
              <Button
                variant="quiet"
                small
                data-add-attribution
                srContext={`for selector ${index + 1}`}
                onclick={() => addAttributionEntry(index)}
                disabled={locked || row.attribution.length >= 8}
              >
                Add attribution label
              </Button>
            </div>
            {#if row.attribution.length > 0}
              <div class="selector-attribution-rows">
                {#each row.attribution as entry, entryIndex (entryIndex)}
                  <div class="selector-attribution-row">
                    <InputField
                      label={`Attribution key ${entryIndex + 1}`}
                      class="mono"
                      placeholder="tier"
                      value={entry.key}
                      disabled={locked}
                      oninput={(event) => updateAttributionEntry(index, entryIndex, { key: event.currentTarget.value })}
                    />
                    <InputField
                      label={`Attribution values ${entryIndex + 1}`}
                      class="mono"
                      placeholder="enterprise, pro"
                      value={entry.values}
                      disabled={locked}
                      oninput={(event) =>
                        updateAttributionEntry(index, entryIndex, { values: event.currentTarget.value })}
                    />
                    <Button
                      variant="quiet"
                      small
                      data-attribution-remove
                      aria-label={`Remove attribution label ${entryIndex + 1} for selector ${index + 1}`}
                      onclick={(event) => removeAttributionEntry(index, entryIndex, event.currentTarget)}
                      disabled={locked}
                    >
                      Remove
                    </Button>
                  </div>
                {/each}
              </div>
            {/if}
          </div>
          <div class="selector-actions">
            <Button
              variant="quiet"
              small
              data-selector-remove
              aria-label={`Remove selector ${index + 1}`}
              onclick={(event) => removeSelector(index, event.currentTarget)}
              disabled={locked}
            >
              Remove selector
            </Button>
          </div>
        </div>
      {/each}
    {:else}
      <p class="selector-hint">Route matching requests to tagged targets or another route.</p>
    {/if}
    {#if !selectorsJsonInvalid}
      <Button class="self-start" data-add-selector onclick={addSelector} disabled={locked}>Add selector</Button>
    {/if}
    <Advanced label="Edit as JSON" open={Boolean(selectorProblem) || selectorsJsonInvalid}>
      <JsonField
        label="Request selectors (JSON)"
        rootType="array"
        error={selectorProblem || undefined}
        template={ROUTE_SELECTORS_TEMPLATE}
        rows={6}
        bind:value={editor.selectorsText}
        onValueChange={editor.touch}
        disabled={locked}
      />
    </Advanced>
  </fieldset>
</section>

<style>
  fieldset {
    display: grid;
    gap: 0.625rem;
  }
  .fallback,
  .retry {
    display: grid;
    grid-template-columns: minmax(10rem, 1fr) minmax(0, 2fr) auto;
    gap: 0.625rem;
    align-items: end;
  }
  .retry {
    grid-template-columns: repeat(auto-fit, minmax(8rem, 1fr));
  }
  .conditions {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem 1rem;
    min-height: var(--control-height);
  }
  .selector-hint {
    margin: 0;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .selector-card {
    display: grid;
    gap: 0.625rem;
    padding: 0.875rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface);
  }
  .selector-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 11rem), 1fr));
    gap: 0.625rem;
  }
  .selector-attribution {
    display: grid;
    gap: 0.5rem;
    padding-top: 0.5rem;
    border-top: 1px solid var(--border);
  }
  .selector-attribution-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }
  .selector-attribution-title {
    font-size: var(--text-caption);
    font-weight: 600;
    color: var(--foreground-muted);
  }
  .selector-attribution-rows {
    display: grid;
    gap: 0.5rem;
  }
  .selector-attribution-row {
    display: grid;
    grid-template-columns: minmax(8rem, 1fr) minmax(10rem, 1.5fr) auto;
    gap: 0.5rem;
    align-items: end;
  }
  .selector-actions {
    display: flex;
    justify-content: flex-end;
  }
  @media (max-width: 64rem) {
    .fallback,
    .selector-attribution-row {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
