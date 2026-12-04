<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import { errorMessage } from '#lib/management/http.js';
  import { stateTitle } from '#lib/format.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import {
    evaluatePolicy as evaluatePolicyAPI,
    type Entry,
    type Policy,
    type Result
  } from './api';

  let {
    clear,
    policies,
    phases,
    canEvaluate,
    evaluatePolicy = $bindable(),
    phase = $bindable(),
    text = $bindable(),
    result = $bindable()
  }: {
    clear: () => void;
    policies: Policy[];
    phases: readonly Entry['phase'][];
    canEvaluate: boolean;
    evaluatePolicy: string;
    phase: Entry['phase'];
    text: string;
    result: Result | null;
  } = $props();

  const evaluateAction = useAction();

  function resetEvaluation() {
    evaluateAction.cancel();
    clear();
  }

  async function evaluate(event: SubmitEvent) {
    event.preventDefault();
    if (evaluateAction.busy || !canEvaluate) return;
    result = null;
    await evaluateAction.run(
      () =>
        evaluatePolicyAPI({
          policy_revision_id: evaluatePolicy,
          phase,
          segments: [{ id: 'text', role: 'user', text }]
        }),
      (value) => {
        result = value;
      },
      { key: 'evaluate', failure: (cause) => errorMessage(cause) }
    );
  }
</script>

{#if evaluateAction.error}<Callout tone="danger">
    {evaluateAction.error}
  </Callout>{/if}

<form class="card form-card" onsubmit={evaluate}>
  <h2>Try a policy</h2>
  <p class="section-help">
    Test a policy without saving the content you enter. External guardrails send
    it to their configured endpoints.
  </p>
  <label class="form-field">
    Policy revision<select required bind:value={evaluatePolicy}>
      <option value="">
        Choose a policy
      </option>{#each policies as value (value.policy_id)}<option
          value={value.revision_id}
        >
          {value.name} · Revision {value.revision}
        </option>{/each}
    </select>
  </label>
  <label class="form-field">
    Phase<select bind:value={phase}>
      {#each phases as value (value)}<option {value}>
          {stateTitle(value)}
        </option>{/each}
    </select>
  </label>
  <label class="form-field full">
    Text<textarea rows="8" required bind:value={text}></textarea>
  </label>
  <div class="page-actions">
    <button
      class="button button-primary"
      disabled={evaluateAction.busy || !canEvaluate}
      aria-busy={evaluateAction.busy || undefined}
    >
      Evaluate
    </button>
    <button class="button button-quiet" type="button" onclick={resetEvaluation}>
      Clear content
    </button>
  </div>
</form>
{#if result}<div class="card stack-card" role="status">
    <h3>{result.blocked ? 'Blocked' : 'Allowed'}</h3>
    <ul>
      {#each result.decisions as decision, index (index)}<li>
          <code>{decision.guardrail_id}</code> · {stateTitle(decision.phase)} · {stateTitle(
            decision.outcome
          )}{decision.categories?.length
            ? ` · ${decision.categories.join(', ')}`
            : ''}
        </li>{/each}
    </ul>
    <pre class="code-block">{result.segments
        .map((segment) => segment.text)
        .join('\n')}</pre>
  </div>{/if}

<style>
  li {
    overflow-wrap: anywhere;
  }
</style>
