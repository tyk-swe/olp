<script lang="ts">
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import Tabs from '#lib/components/Tabs.svelte';
  import RoutingDecisions from '#lib/features/routes/routing/RoutingDecisions.svelte';
  import { decisionRows } from '#lib/features/routes/routing/routingExplanation.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import PlaygroundComposer from './PlaygroundComposer.svelte';
  import PlaygroundResult from './PlaygroundResult.svelte';
  import RealtimeTrace from './RealtimeTrace.svelte';
  import { untrack } from 'svelte';
  import { PlaygroundState } from './playgroundState.svelte';

  const VIEWS = [
    { key: 'live', label: 'Live playground' },
    { key: 'realtime', label: 'Realtime trace' }
  ] as const;

  let { initialRoute = '' }: { initialRoute?: string } = $props();
  const playground = untrack(() => new PlaygroundState(initialRoute));
  const view = $derived(VIEWS.find((item) => item.key === page.url.searchParams.get('view'))?.key ?? 'live');
  const tabs = [
    { label: 'Live playground', href: resolve('playground') },
    { label: 'Realtime trace', href: `${resolve('playground')}?view=realtime` }
  ] as const;
</script>

<PageTitle title="Playground" />

<PageHeader title="Playground" />

<Tabs label="Playground" {tabs} active={tabs[VIEWS.findIndex((item) => item.key === view)]?.href} />

{#if view === 'realtime'}
  <RealtimeTrace />
{:else}
  <div class="playground-grid">
    <PlaygroundComposer {playground} />

    <PlaygroundResult {playground} />
  </div>

  {#if playground.explanation}
    <section class="card stack-card">
      <h2>Routing explanation</h2>
      <p class="section-help">
        {playground.explanation.dryRun ? 'Dry run, no provider request sent.' : 'From the request that just ran.'}
      </p>
      <RoutingDecisions rows={decisionRows(playground.explanation.decisions)} />
    </section>
  {/if}
{/if}

<style>
  .playground-grid {
    display: grid;
    grid-template-columns: minmax(0, 0.9fr) minmax(0, 1.1fr);
    gap: var(--space);
    align-items: start;
  }
  @media (max-width: 64rem) {
    .playground-grid {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
