<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import RoutingDecisions from '#lib/features/routes/routing/RoutingDecisions.svelte';
  import { decisionRows } from '#lib/features/routes/routing/routingExplanation.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import AudioTranslationPlayground from './AudioTranslationPlayground.svelte';
  import NativeOperationPlayground from './NativeOperationPlayground.svelte';
  import PlaygroundComposer from './PlaygroundComposer.svelte';
  import PlaygroundResult from './PlaygroundResult.svelte';
  import RealtimeTrace from './RealtimeTrace.svelte';
  import StrictToolPlayground from './StrictToolPlayground.svelte';
  import { PlaygroundState } from './playgroundState.svelte';

  const playground = new PlaygroundState();
</script>

<PageTitle title="Playground" />

<PageHeader title="Playground" />

<div class="playground-grid">
  <PlaygroundComposer {playground} />

  <PlaygroundResult {playground} />
</div>

{#if playground.plan.kind === 'native'}
  {#key `${playground.model.trim()}:${playground.plan.operation}:${playground.templateKey}`}
    <NativeOperationPlayground
      route={playground.model.trim()}
      operation={playground.plan.operation}
      requestText={playground.rawJson}
      bind:dialect={playground.nativeDialect}
    />
  {/key}
{:else if playground.plan.kind === 'strict'}
  {#key playground.model.trim()}
    <StrictToolPlayground route={playground.model.trim()} requestText={playground.rawJson} />
  {/key}
{:else if playground.plan.kind === 'unavailable'}
  <div class="strict-client-unavailable">
    <Callout tone="info">
      Use a native client or select Advanced, Generation, OpenAI and the negotiated tool template.
    </Callout>
  </div>
{:else if playground.plan.kind === 'audio'}
  {#key playground.model.trim()}<AudioTranslationPlayground route={playground.model.trim()} />{/key}
{:else if playground.plan.kind === 'realtime'}
  <RealtimeTrace />
{/if}

{#if playground.explanation}<section class="card stack-card">
    <h2>Routing explanation</h2>
    <p class="section-help">
      {playground.explanation.dryRun ? 'Dry run, no provider request sent.' : 'From the request that just ran.'}
    </p>
    <RoutingDecisions rows={decisionRows(playground.explanation.decisions)} />
  </section>{/if}

<style>
  .strict-client-unavailable {
    margin-top: var(--space);
  }
  .playground-grid {
    display: grid;
    grid-template-columns: minmax(0, 0.9fr) minmax(0, 1.1fr);
    gap: var(--space);
    margin-top: var(--space);
    align-items: start;
  }
  @media (max-width: 64rem) {
    .playground-grid {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
