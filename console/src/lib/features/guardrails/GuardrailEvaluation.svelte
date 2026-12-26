<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { stateTitle } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import { GUARDRAIL_PHASES } from '#lib/management/enums.js';
  import { evaluatePolicy as evaluatePolicyAPI, type Policy, type Result } from './api';

  let { policies, canEvaluate }: { policies: Policy[]; canEvaluate: boolean } = $props();

  const evaluateAction = useAction();
  let policy = $state('');
  let phase = $state<(typeof GUARDRAIL_PHASES)[number]>('input');
  let text = $state('');
  let result = $state<Result | null>(null);
  const policyOptions = $derived(
    policies.map((value) => ({ value: value.revision_id, label: `${value.name} · Revision ${value.revision}` }))
  );
  const phaseOptions = GUARDRAIL_PHASES.map((value) => ({ value, label: stateTitle(value) }));

  function clear() {
    evaluateAction.cancel();
    text = '';
    result = null;
  }

  async function evaluate(event: SubmitEvent) {
    event.preventDefault();
    if (evaluateAction.busy || !canEvaluate) return;
    result = null;
    await evaluateAction.run(
      () => evaluatePolicyAPI({ policy_revision_id: policy, phase, segments: [{ id: 'text', role: 'user', text }] }),
      (value) => {
        result = value;
      },
      { key: 'evaluate', failure: (cause) => errorMessage(cause) }
    );
  }
</script>

<FormErrorSummary message={evaluateAction.error} />

<form class="card form-card" onsubmit={evaluate}>
  <h2>Try a policy</h2>
  <p class="section-help">External guardrails send input to their configured endpoints.</p>
  <FormRequiredLegend />
  <SelectField
    label="Policy revision"
    required
    placeholder="Choose a policy"
    options={policyOptions}
    bind:value={policy}
  />
  <SelectField label="Phase" options={phaseOptions} bind:value={phase} />
  <TextareaField full label="Text" rows={8} required bind:value={text} />
  <div class="page-actions">
    <Button variant="primary" type="submit" busy={evaluateAction.busy} disabled={!canEvaluate}>Evaluate</Button>
    <Button variant="quiet" onclick={clear}>Clear content</Button>
  </div>
</form>
{#if result}<div class="card stack-card" role="status">
    <h3>{result.blocked ? 'Blocked' : 'Allowed'}</h3>
    <ul>
      {#each result.decisions as decision, index (index)}<li>
          <code>{decision.guardrail_id}</code> · {stateTitle(decision.phase)} · {stateTitle(decision.outcome)}{decision
            .categories?.length
            ? ` · ${decision.categories.join(', ')}`
            : ''}
        </li>{/each}
    </ul>
    <CodeBlock label="Evaluated text segments">{result.segments.map((segment) => segment.text).join('\n')}</CodeBlock>
  </div>{/if}

<style>
  li {
    overflow-wrap: anywhere;
  }
</style>
