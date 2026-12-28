<script lang="ts">
  import { untrack } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import StatusBadge, { type StatusTone } from '#lib/components/StatusBadge.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { stateTitle } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import { GUARDRAIL_ACTIONS, GUARDRAIL_PHASES } from '#lib/management/enums.js';
  import type { Definition } from '#lib/domain/guardrails/api.js';
  import { guardrailTypeLabel } from '#lib/domain/guardrails/labels.js';
  import {
    compareGuardrails as compareGuardrailsAPI,
    type CompareItemResult,
    type CompareTarget,
    type Policy
  } from './api';
  import { createGuardrailNameResolver } from './nameResolver';

  const MAX_TARGETS = 8;

  type GuardrailAction = (typeof GUARDRAIL_ACTIONS)[number];

  interface SelectedTarget {
    key: string;
    kind: 'check' | 'policy';
    name: string;
    subtitle: string;
    revision?: number;
    target: CompareTarget;
  }

  interface ComparisonCard {
    meta: SelectedTarget;
    result: CompareItemResult;
  }

  let {
    definitions = [],
    policies,
    canEvaluate,
    initialPolicyRevisionId = '',
    compact = false
  }: {
    definitions?: Definition[];
    policies: Policy[];
    canEvaluate: boolean;
    initialPolicyRevisionId?: string;
    compact?: boolean;
  } = $props();

  const evaluateAction = useAction();
  let selectedCheckRevisions = $state<string[]>([]);
  let selectedPolicyRevisions = $state<string[]>(
    untrack(() => (initialPolicyRevisionId ? [initialPolicyRevisionId] : []))
  );
  let checkActions = $state<Record<string, GuardrailAction>>({});
  let phase = $state<(typeof GUARDRAIL_PHASES)[number]>('input');
  let text = $state('');
  let showIds = $state(false);
  let cards = $state<ComparisonCard[] | null>(null);

  const phaseOptions = GUARDRAIL_PHASES.map((value) => ({ value, label: stateTitle(value) }));
  const actionOptions = GUARDRAIL_ACTIONS.map((value) => ({ value, label: stateTitle(value) }));

  const activeDefinitions = $derived(definitions.filter((value) => !value.retired_at));
  const activePolicies = $derived(policies.filter((value) => !value.retired_at));

  const resolver = $derived(createGuardrailNameResolver(definitions, policies));

  const selectedTargets = $derived.by<SelectedTarget[]>(() => {
    const items: SelectedTarget[] = [];
    for (const def of activeDefinitions) {
      if (!selectedCheckRevisions.includes(def.revision_id)) continue;
      const action = checkActions[def.revision_id] ?? 'block';
      items.push({
        key: `check:${def.revision_id}`,
        kind: 'check',
        name: def.name,
        subtitle: guardrailTypeLabel(def.type),
        revision: def.revision,
        target: { guardrail_revision_id: def.revision_id, action }
      });
    }
    for (const pol of activePolicies) {
      if (!selectedPolicyRevisions.includes(pol.revision_id)) continue;
      items.push({
        key: `policy:${pol.revision_id}`,
        kind: 'policy',
        name: pol.name,
        subtitle: 'Policy',
        revision: pol.revision,
        target: { policy_revision_id: pol.revision_id }
      });
    }
    return items;
  });

  const selectedCount = $derived(selectedTargets.length);
  const atLimit = $derived(selectedCount >= MAX_TARGETS);
  const evaluationStatus = $derived.by(() => {
    if (evaluateAction.busy || evaluateAction.error || !cards) return '';
    return `Evaluation complete. ${cards.length} ${cards.length === 1 ? 'target' : 'targets'} evaluated.`;
  });

  function toggleCheck(revisionId: string, checked: boolean) {
    if (checked) {
      if (selectedCheckRevisions.includes(revisionId) || atLimit) return;
      selectedCheckRevisions = [...selectedCheckRevisions, revisionId];
      if (!checkActions[revisionId]) {
        checkActions = { ...checkActions, [revisionId]: 'block' };
      }
    } else {
      selectedCheckRevisions = selectedCheckRevisions.filter((id) => id !== revisionId);
    }
  }

  function togglePolicy(revisionId: string, checked: boolean) {
    if (checked) {
      if (selectedPolicyRevisions.includes(revisionId) || atLimit) return;
      selectedPolicyRevisions = [...selectedPolicyRevisions, revisionId];
    } else {
      selectedPolicyRevisions = selectedPolicyRevisions.filter((id) => id !== revisionId);
    }
  }

  function setCheckAction(revisionId: string, action: GuardrailAction) {
    checkActions = { ...checkActions, [revisionId]: action };
  }

  function clear() {
    evaluateAction.cancel();
    text = '';
    cards = null;
  }

  function verdictBadge(item: CompareItemResult): { label: string; tone: StatusTone } {
    if (item.error && !item.blocked) return { label: 'Error', tone: 'danger' };
    if (item.blocked) return { label: item.error ? 'Blocked (error)' : 'Blocked', tone: 'danger' };
    if (item.decisions.some((d) => d.outcome === 'redacted')) return { label: 'Redacted', tone: 'warning' };
    if (item.decisions.some((d) => d.outcome === 'masked')) return { label: 'Masked', tone: 'warning' };
    if (item.decisions.some((d) => d.outcome === 'annotated')) return { label: 'Annotated', tone: 'accent' };
    return { label: 'Allowed', tone: 'success' };
  }

  function totalLatencyMs(item: CompareItemResult): number {
    return item.decisions.reduce((sum, decision) => sum + (decision.latency_ms ?? 0), 0);
  }

  async function evaluate(event: SubmitEvent) {
    event.preventDefault();
    if (evaluateAction.busy || !canEvaluate || selectedTargets.length === 0) return;
    cards = null;
    const snapshot = selectedTargets.map((item) => ({ ...item, target: { ...item.target } }));
    await evaluateAction.run(
      () =>
        compareGuardrailsAPI({
          phase,
          segments: [
            { id: 'text', role: phase === 'output' || phase === 'output_stream' ? 'assistant' : 'user', text }
          ],
          targets: snapshot.map((item) => item.target)
        }),
      (value) => {
        cards = value.results.map((result, index) => ({ meta: snapshot[index], result }));
      },
      { key: 'compare', failure: (cause) => errorMessage(cause) }
    );
  }
</script>

<FormErrorSummary message={evaluateAction.error} />

<form class="card form-card" class:compact onsubmit={evaluate}>
  <div class="form-header">
    <div>
      {#if !compact}<h2>Try &amp; compare guardrails</h2>{/if}
      <p class="section-help">
        Test standalone checks before adding them to a policy, or compare up to {MAX_TARGETS} checks and policies side by
        side.
      </p>
    </div>
    <span class="selection-counter" aria-live="polite">{selectedCount} / {MAX_TARGETS} selected</span>
  </div>

  <Callout tone="warning" title="External endpoints">
    External guardrails transmit sample text to their configured endpoints. Avoid pasting production secrets or personal
    data unless the target endpoint is authorized for it.
  </Callout>

  <div class="target-groups">
    <fieldset class="target-group">
      <legend>Standalone checks</legend>
      {#if activeDefinitions.length === 0}
        <p class="section-help">No checks available yet. Create a check on the Checks tab to test it here.</p>
      {:else}
        <div class="target-list">
          {#each activeDefinitions as def (def.revision_id)}
            {@const checked = selectedCheckRevisions.includes(def.revision_id)}
            <div class="target-row" class:selected={checked}>
              <CheckField
                {checked}
                disabled={!checked && atLimit}
                onchange={(event) => toggleCheck(def.revision_id, event.currentTarget.checked)}
              >
                <span class="target-label">
                  <span class="target-name">{def.name}</span>
                  <span class="target-meta">{guardrailTypeLabel(def.type)} · Rev {def.revision}</span>
                </span>
              </CheckField>
              {#if checked}
                <div class="target-action">
                  <SelectField
                    label={`Action for ${def.name}`}
                    options={actionOptions}
                    value={checkActions[def.revision_id] ?? 'block'}
                    onchange={(event) => setCheckAction(def.revision_id, event.currentTarget.value as GuardrailAction)}
                  />
                </div>
              {/if}
            </div>
          {/each}
        </div>
      {/if}
    </fieldset>

    <fieldset class="target-group">
      <legend>Saved policies</legend>
      {#if activePolicies.length === 0}
        <p class="section-help">No saved policies available yet.</p>
      {:else}
        <div class="target-list">
          {#each activePolicies as pol (pol.revision_id)}
            {@const checked = selectedPolicyRevisions.includes(pol.revision_id)}
            <div class="target-row" class:selected={checked}>
              <CheckField
                {checked}
                disabled={!checked && atLimit}
                onchange={(event) => togglePolicy(pol.revision_id, event.currentTarget.checked)}
              >
                <span class="target-label">
                  <span class="target-name">{pol.name}</span>
                  <span class="target-meta">{pol.revision != null ? `Rev ${pol.revision}` : 'Latest revision'}</span>
                </span>
              </CheckField>
            </div>
          {/each}
        </div>
      {/if}
    </fieldset>
  </div>

  <FormRequiredLegend />
  <SelectField label="Phase" options={phaseOptions} bind:value={phase} />
  <TextareaField full label="Text" rows={6} required bind:value={text} />

  <div class="page-actions">
    <Button variant="primary" type="submit" busy={evaluateAction.busy} disabled={!canEvaluate || selectedCount === 0}>
      {selectedCount > 1 ? `Compare (${selectedCount})` : 'Evaluate'}
    </Button>
    <Button variant="quiet" onclick={clear}>Clear content</Button>
  </div>
</form>

<p class="sr-only" role="status" aria-atomic="true">{evaluationStatus}</p>

{#if cards}
  <section class="compare-results" aria-label="Comparison results">
    <div class="results-toolbar">
      <CheckField label="Show IDs" bind:checked={showIds} />
    </div>
    <div class="compare-grid">
      {#each cards as card (card.meta.key)}
        {@const verdict = verdictBadge(card.result)}
        <article class="card stack-card compare-card">
          <div class="card-header">
            <div class="card-title">
              <h3>{card.meta.name}</h3>
              <p class="card-subtitle">
                {card.meta.subtitle}{#if card.meta.revision != null}
                  · Rev {card.meta.revision}{/if}{#if card.result.action}
                  · {stateTitle(card.result.action)}{/if}
              </p>
            </div>
            <StatusBadge label={verdict.label} tone={verdict.tone} />
          </div>

          <div class="card-metrics">
            <span>Latency: <strong>{totalLatencyMs(card.result)} ms</strong></span>
            <span>Decisions: <strong>{card.result.decisions.length}</strong></span>
          </div>

          {#if card.result.error}
            <Callout tone="danger" title="Evaluation error">{card.result.error}</Callout>
          {/if}

          {#if card.result.decisions.length > 0}
            <ul class="decision-list">
              {#each card.result.decisions as decision, index (index)}
                {@const check = resolver.resolveCheck(decision.guardrail_id, decision.revision)}
                <li>
                  <div class="decision-main">
                    <span class="decision-name">{check.name}</span>
                    <span class="decision-phase">{stateTitle(decision.phase)}</span>
                    <span class="decision-outcome">{stateTitle(decision.outcome)}</span>
                    <span class="decision-latency">{decision.latency_ms} ms</span>
                  </div>
                  {#if showIds}
                    <div class="decision-id"><code>{decision.guardrail_id}</code></div>
                  {/if}
                  {#if decision.categories?.length}
                    <div class="decision-categories">
                      {#each decision.categories as category (category)}
                        <StatusBadge label={category} tone="neutral" />
                      {/each}
                    </div>
                  {/if}
                </li>
              {/each}
            </ul>
          {/if}

          {#if card.result.segments.length > 0}
            <CodeBlock label="Evaluated text">
              {card.result.segments.map((segment) => segment.text).join('\n')}
            </CodeBlock>
          {/if}
        </article>
      {/each}
    </div>
  </section>
{/if}

<style>
  .form-header {
    grid-column: 1 / -1;
    display: flex;
    flex-wrap: wrap;
    align-items: flex-start;
    justify-content: space-between;
    gap: 0.75rem 1rem;
  }

  .selection-counter {
    font-size: var(--text-body-sm);
    font-weight: 500;
    color: var(--foreground-muted);
    white-space: nowrap;
  }

  .target-groups {
    grid-column: 1 / -1;
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(18rem, 1fr));
    gap: 1rem;
    align-items: start;
  }

  .target-group {
    margin: 0;
    padding: 0.875rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface-subtle);
    min-width: 0;
  }

  .target-group legend {
    padding: 0 0.375rem;
    font-size: var(--text-body-sm);
    font-weight: 600;
    color: var(--foreground);
  }

  .target-list {
    display: grid;
    grid-template-columns: 1fr;
    align-content: start;
    gap: 0.5rem;
    max-height: 24rem;
    overflow-y: auto;
    width: 100%;
  }

  .target-row {
    display: grid;
    gap: 0.5rem;
    padding: 0.5rem 0.625rem;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-item);
    background: var(--surface);
  }

  .target-row.selected {
    border-color: var(--border-selected);
    background: var(--surface-selected);
  }

  .target-label {
    display: grid;
    gap: 0.125rem;
    min-width: 0;
  }

  .target-name {
    font-weight: 500;
    color: var(--foreground);
    overflow-wrap: anywhere;
  }

  .target-meta {
    font-size: var(--text-caption);
    color: var(--foreground-muted);
  }

  .target-action {
    padding-left: 1.5rem;
  }

  .compare-results {
    margin-top: var(--space);
  }

  .results-toolbar {
    display: flex;
    justify-content: flex-end;
    margin-bottom: 0.75rem;
  }

  .decision-phase,
  .decision-outcome {
    color: var(--foreground-muted);
  }

  .decision-id {
    margin-top: 0.25rem;
    font-size: var(--text-caption);
    color: var(--foreground-muted);
  }

  .compare-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(17rem, 1fr));
    gap: var(--space);
    align-items: start;
  }

  .compare-card {
    min-width: 0;
  }

  .card-header {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 0.75rem;
  }

  .card-title {
    min-width: 0;
  }

  .card-title h3 {
    margin: 0;
    overflow-wrap: anywhere;
  }

  .card-subtitle {
    margin: 0.125rem 0 0;
    font-size: var(--text-caption);
    color: var(--foreground-muted);
  }

  .card-metrics {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem 1rem;
    font-size: var(--text-body-sm);
    color: var(--foreground-muted);
  }

  .card-metrics strong {
    color: var(--foreground);
  }

  .decision-list {
    margin: 0;
    padding: 0;
    list-style: none;
    display: grid;
    gap: 0.5rem;
  }

  .decision-list li {
    padding: 0.5rem 0.625rem;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-item);
    background: var(--surface-subtle);
    overflow-wrap: anywhere;
  }

  .decision-main {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: 0.375rem 0.625rem;
    font-size: var(--text-body-sm);
  }

  .decision-name {
    font-weight: 500;
    color: var(--foreground);
  }

  .decision-outcome {
    color: var(--foreground-muted);
  }

  .decision-latency {
    margin-left: auto;
    font-family: var(--font-mono);
    font-size: var(--text-caption);
    color: var(--foreground-subtle);
  }

  .decision-categories {
    display: flex;
    flex-wrap: wrap;
    gap: 0.375rem;
    margin-top: 0.375rem;
  }
</style>
