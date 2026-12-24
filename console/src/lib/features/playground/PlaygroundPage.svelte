<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import RoutingDecisions from '#lib/features/routes/routing/RoutingDecisions.svelte';
  import { decisionRows } from '#lib/features/routes/routing/routingExplanation.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import AudioTranslationPlayground from './AudioTranslationPlayground.svelte';
  import NativeOperationPlayground from './NativeOperationPlayground.svelte';
  import PlaygroundCompareView from './PlaygroundCompareView.svelte';
  import PlaygroundComposer from './PlaygroundComposer.svelte';
  import PlaygroundExportDialog from './PlaygroundExportDialog.svelte';
  import PlaygroundResult from './PlaygroundResult.svelte';
  import RealtimeTrace from './RealtimeTrace.svelte';
  import StrictToolPlayground from './StrictToolPlayground.svelte';
  import { PlaygroundState } from './playgroundState.svelte';

  const playground = new PlaygroundState();

  const viewModes = [
    { value: 'single', label: 'Single' },
    { value: 'compare', label: 'Compare' }
  ];
</script>

<PageTitle title="Playground" />

<PageHeader title="Playground">
  {#snippet actions()}
    <div class="header-toolbar">
      <SegmentedRadioGroup
        label="Playground mode"
        name="playground-view-mode"
        value={playground.viewMode}
        items={viewModes}
        onChange={(value) => {
          if (value === 'single' || value === 'compare') playground.setViewMode(value);
        }}
      />
      {#if playground.viewMode === 'compare'}
        <label class="surface-select-inline">
          <span class="surface-prefix">Client surface:</span>
          <select aria-label="Compare client surface" bind:value={playground.surface}>
            <option value="openai">OpenAI</option>
            <option value="anthropic">Anthropic</option>
            <option value="gemini">Gemini</option>
          </select>
        </label>
      {/if}
      <Button small onclick={() => (playground.exportOpen = true)}>
        <NavIcon name="code" size={14} />
        Export code
      </Button>
      {#if playground.viewMode === 'compare'}
        <Button small onclick={playground.compare.clearAll}>Clear</Button>
      {/if}
    </div>
  {/snippet}
</PageHeader>

{#if playground.viewMode === 'compare'}
  <PlaygroundCompareView {playground} />
{:else}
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
{/if}

{#if playground.exportOpen}
  <PlaygroundExportDialog {playground} onClose={() => (playground.exportOpen = false)} />
{/if}

<style>
  .header-toolbar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
  }
  .surface-select-inline {
    display: inline-flex;
    align-items: center;
    gap: 0.375rem;
    min-height: var(--control-height-sm);
    padding: 0 0.5rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface);
    font-size: var(--text-control-sm);
  }
  .surface-prefix {
    color: var(--foreground-muted);
    white-space: nowrap;
  }
  .surface-select-inline select {
    border: 0;
    background: transparent;
    padding: 0.125rem 0.25rem;
    font-weight: 600;
    color: var(--foreground);
  }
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
