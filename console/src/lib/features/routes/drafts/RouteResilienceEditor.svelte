<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import type { RouteDraftEditorState } from './routeDraftEditor.svelte.js';
  import { fallbackConditions, retryClasses, type FallbackCondition, type RetryClass } from './routeBehavior.js';
  import type { components } from '#lib/management/schema.js';
  const affinityLabels: Record<components['schemas']['RouteAffinity']['source'], string> = {
    cache_key: 'Prompt cache key',
    label: 'Attribution label'
  };
  let { editor }: { editor: RouteDraftEditorState } = $props();
  const locked = $derived(!editor.canManage || Boolean(editor.busy));
  const selectorProblem = $derived(typeof editor.selectors === 'string' ? editor.selectors : '');

  function addFallback() {
    editor.behavior.fallbacks.push({ route: '', on: ['exhausted'] });
    editor.touch();
  }
  function removeFallback(index: number) {
    editor.behavior.fallbacks.splice(index, 1);
    editor.touch();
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

  <fieldset>
    <legend>Fallback routes</legend>
    {#each editor.behavior.fallbacks as fallback, index (index)}
      <div class="fallback">
        <InputField label="Route slug" bind:value={fallback.route} oninput={editor.touch} disabled={locked} />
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
          aria-label={`Remove fallback ${index + 1}`}
          onclick={() => removeFallback(index)}
          disabled={locked}
        >
          Remove
        </Button>
      </div>
    {/each}
    <Button class="self-start" onclick={addFallback} disabled={locked || editor.behavior.fallbacks.length >= 4}>
      Add fallback
    </Button>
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

  <div class="selectors">
    <TextareaField
      label="Request selectors (JSON)"
      error={selectorProblem || undefined}
      class="mono"
      rows={6}
      spellcheck="false"
      bind:value={editor.selectorsText}
      oninput={editor.touch}
      disabled={locked}
    />
    <small>
      Example
      <code>
        [{'{'}"id": "short", "when": {'{'}"max_input_tokens": 2000}, "tags": ["small"]}]
      </code>
    </small>
  </div>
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
  @media (max-width: 64rem) {
    .fallback {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
