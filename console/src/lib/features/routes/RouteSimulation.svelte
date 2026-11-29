<script lang="ts">
  import RoutingDecisions from './RoutingDecisions.svelte';
  import {
    decisionRows,
    simulationRows
  } from '#lib/features/routes/routingExplanation.js';
  import type { RouteDraftEditorState } from '#lib/features/routes/routeDraftEditor.svelte.js';
  let { editor }: { editor: RouteDraftEditorState } = $props();
  const words = (code: string) => code.replaceAll('_', ' ');
</script>

{#if editor.simulation}<section
    class="card stack-card simulation"
    aria-labelledby="simulation-heading"
  >
    <h2 id="simulation-heading">Attempt explanation</h2>
    <p class="section-help">
      Plan only, so no provider request is sent. Operation
      <code>{editor.simulation.operation}</code>, surface
      <code>{editor.simulation.surface}</code>, mode
      <code>{editor.simulation.mode}</code>, seed
      <code>{editor.simulation.deterministic_seed}</code>.
    </p>
    {#if editor.simulation.selectors.length}<ol
        class="trace"
        aria-label="Selectors evaluated"
      >
        {#each editor.simulation.selectors as outcome (outcome.id)}<li
            class:matched={outcome.matched}
          >
            <code>{outcome.id}</code>
            {words(outcome.outcome)}{#if outcome.label}
              · label <code>{outcome.label}</code>{/if}
          </li>{/each}
      </ol>{/if}
    {#if editor.simulation.affinity}<p class="section-help">
        Session affinity by {words(
          editor.simulation.affinity.source
        )}{#if editor.simulation.affinity.label}
          <code>{editor.simulation.affinity.label}</code>{/if}:
        {editor.simulation.affinity.session
          ? 'the sample request carries a session, so its attempts stay on one target and slot.'
          : 'the sample request carries no session key, so the seed orders targets.'}
      </p>{/if}
    <RoutingDecisions rows={simulationRows(editor.simulation.targets)} />
    {#each editor.simulation.legs as leg, index (index)}
      <h3>
        {leg.via === 'selector' ? 'Delegated to' : 'Falls back to'}
        <code>{leg.route}</code>
      </h3>
      <RoutingDecisions rows={decisionRows(leg.decisions)} />
    {/each}
    {#if editor.simulation.fallbacks.length}<h3>Fallback routes</h3>
      <ul class="fallbacks">
        {#each editor.simulation.fallbacks as step, index (index)}<li>
            <code>{step.from}</code> falls back to <code>{step.route}</code> on
            {step.conditions.map(words).join(', ')}:
            <strong>{words(step.outcome)}</strong>
          </li>{/each}
      </ul>{/if}
  </section>{/if}

<style>
  .trace,
  .fallbacks {
    display: grid;
    gap: 0.25rem;
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }
  .trace .matched {
    color: var(--foreground);
    font-weight: 600;
  }
  code {
    font-size: var(--text-control-sm);
    overflow-wrap: anywhere;
  }
</style>
