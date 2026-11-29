<script lang="ts">
  import { errorMessage } from '#lib/management/http.js';
  import { stateTitle } from '#lib/format.js';
  import { readResult } from '#lib/editing/result.js';
  import {
    evaluatePolicy as evaluatePolicyAPI,
    type Entry,
    type Policy,
    type Result
  } from './api';

  let {
    capture,
    policies,
    phases,
    busy,
    canEvaluate,
    evaluating = $bindable(),
    error = $bindable(),
    evaluatePolicy = $bindable(),
    phase = $bindable(),
    text = $bindable(),
    result = $bindable()
  }: {
    capture: () => () => boolean;
    policies: Policy[];
    phases: readonly Entry['phase'][];
    busy: boolean;
    canEvaluate: boolean;
    evaluating: boolean;
    error: string;
    evaluatePolicy: string;
    phase: Entry['phase'];
    text: string;
    result: Result | null;
  } = $props();

  async function evaluate(event: SubmitEvent) {
    event.preventDefault();
    const current = capture();
    evaluating = true;
    error = '';
    result = null;
    const evaluated = await readResult(() =>
      evaluatePolicyAPI({
        policy_revision_id: evaluatePolicy,
        phase,
        segments: [{ id: 'text', role: 'user', text }]
      })
    );
    if (!current()) return;
    evaluating = false;
    if (evaluated.ok) result = evaluated.value;
    else error = errorMessage(evaluated.error);
  }
</script>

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
      disabled={busy || !canEvaluate}
      aria-busy={evaluating || undefined}
    >
      Evaluate
    </button>
    <button
      class="button button-quiet"
      type="button"
      onclick={() => {
        text = '';
        result = null;
      }}
    >
      Clear content
    </button>
  </div>
</form>
{#if result}<div class="card stack-card" role="status">
    <h3>{result.blocked ? 'Blocked' : 'Allowed'}</h3>
    <ul>
      {#each result.decisions as decision (`${decision.guardrail_id}-${decision.phase}-${decision.outcome}`)}<li>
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
