<script lang="ts">
  import type { RouteSimulation } from '#lib/features/routes/api.js';
  import RoutingDecisions from '#lib/features/routes/routing/RoutingDecisions.svelte';
  import { decisionRows, simulationRows } from '#lib/features/routes/routing/routingExplanation.js';
  import type { RouteDraftEditorState } from './routeDraftEditor.svelte.js';
  let { editor }: { editor: RouteDraftEditorState } = $props();
  const hasLegAttempt = $derived(
    editor.simulation?.legs.some((leg) => leg.decisions.some((decision) => decision.attempt != null))
  );
  const words = (code: string) => code.replaceAll('_', ' ');
</script>

{#snippet routeTrace({ selectors, affinity }: Pick<RouteSimulation, 'selectors' | 'affinity'>)}
  {#if selectors.length}
    <ol class="trace" aria-label="Selectors evaluated">
      {#each selectors as outcome (outcome.id)}
        <li class:matched={outcome.matched}>
          <code>{outcome.id}</code>
          {words(outcome.outcome)}
          {#if outcome.label}· label <code>{outcome.label}</code>{/if}
        </li>
      {/each}
    </ol>
  {/if}
  {#if affinity}
    <p class="section-help">
      Session affinity by {words(affinity.source)}{#if affinity.label}&nbsp;<code>{affinity.label}</code>{/if}:
      {affinity.session
        ? 'the sample request carries a session, so its attempts stay on one target and slot.'
        : 'the sample request carries no session key, so the seed orders targets.'}
    </p>
  {/if}
{/snippet}

{#if editor.simulation}<section class="card stack-card simulation" aria-labelledby="simulation-heading">
    <h2 id="simulation-heading">Attempt explanation</h2>
    <p class="section-help">
      Plan only, so no provider request is sent. Operation
      <code>{editor.simulation.operation}</code>, surface
      <code>{editor.simulation.surface}</code>, mode
      <code>{editor.simulation.mode}</code>, seed
      <code>{editor.simulation.deterministic_seed}</code>.
    </p>
    {@render routeTrace(editor.simulation)}
    <RoutingDecisions rows={simulationRows(editor.simulation.targets)} showEmpty={!hasLegAttempt} />
    {#each editor.simulation.legs as leg, index (index)}
      <h3>
        {leg.via === 'selector' ? 'Delegated to' : 'Falls back to'}
        <code>{leg.route}</code>
      </h3>
      {@render routeTrace(leg)}
      <RoutingDecisions rows={decisionRows(leg.decisions)} showEmpty={false} />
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
