<script lang="ts">
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Tabs from '#lib/components/Tabs.svelte';
  import RoutingDecisions from '#lib/features/routes/routing/RoutingDecisions.svelte';
  import { decisionRows } from '#lib/features/routes/routing/routingExplanation.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import PlaygroundCompareView from './PlaygroundCompareView.svelte';
  import PlaygroundComposer from './PlaygroundComposer.svelte';
  import PlaygroundExportDialog from './PlaygroundExportDialog.svelte';
  import PlaygroundRecentsDrawer from './PlaygroundRecentsDrawer.svelte';
  import PlaygroundResult from './PlaygroundResult.svelte';
  import PlaygroundSavePromptDialog from './PlaygroundSavePromptDialog.svelte';
  import RealtimeTrace from './RealtimeTrace.svelte';
  import { untrack } from 'svelte';
  import { PlaygroundState } from './playgroundState.svelte';

  const VIEWS = [
    { key: 'live', label: 'Live playground' },
    { key: 'realtime', label: 'Realtime trace' }
  ] as const;

  let {
    initialRoute = '',
    initialSurface = '',
    initialOperation = '',
    initialPrompt = '',
    initialRevision = '',
    initialReplayRequestId = ''
  }: {
    initialRoute?: string;
    initialSurface?: string;
    initialOperation?: string;
    initialPrompt?: string;
    initialRevision?: string;
    initialReplayRequestId?: string;
  } = $props();
  const playground = untrack(
    () =>
      new PlaygroundState({
        route: initialRoute,
        surface: initialSurface,
        operation: initialOperation,
        prompt: initialPrompt,
        revision: initialRevision,
        replayRequestId: initialReplayRequestId
      })
  );
  const viewModes = [
    { value: 'single', label: 'Single' },
    { value: 'compare', label: 'Compare' }
  ];
  const view = $derived(VIEWS.find((item) => item.key === page.url.searchParams.get('view'))?.key ?? 'live');
  const tabs = [
    { label: 'Live playground', href: resolve('playground') },
    { label: 'Realtime trace', href: `${resolve('playground')}?view=realtime` }
  ] as const;
</script>

<PageTitle title="Playground" />

<PageHeader title="Playground">
  {#snippet actions()}
    {#if view === 'live'}
      <div class="header-toolbar">
        <SegmentedRadioGroup
          label="Playground mode"
          name="playground-view-mode"
          value={playground.viewMode}
          items={viewModes}
          hideLabel
          onChange={(value) => {
            if (value === 'single' || value === 'compare') playground.setViewMode(value);
          }}
        />
        {#if playground.viewMode === 'compare'}
          <label class="surface-select-inline">
            <span class="surface-prefix">Client surface:</span>
            <SelectField
              inline
              label="Compare client surface"
              bind:value={playground.surface}
              options={[
                { value: 'openai', label: 'OpenAI' },
                { value: 'anthropic', label: 'Anthropic' },
                { value: 'gemini', label: 'Gemini' }
              ]}
            />
          </label>
        {/if}
        {#if playground.history.canPersist}
          <Button
            small
            onclick={() => {
              playground.history.recentsOpen = true;
            }}
          >
            <NavIcon name="sidebar" size={14} />
            {playground.history.sessions.length > 0 ? `Recents (${playground.history.sessions.length})` : 'Recents'}
          </Button>
          <Button
            small
            busy={playground.running || playground.compare.running}
            disabled={playground.running || playground.compare.running}
            onclick={playground.history.startNewSession}
          >
            <NavIcon name="plus" size={14} />
            New session
          </Button>
        {/if}
        <Button small onclick={() => (playground.exportOpen = true)}>
          <NavIcon name="code" size={14} />
          Export code
        </Button>
        {#if playground.viewMode === 'compare'}
          <Button small disabled={playground.compare.running} onclick={playground.compare.clearAll}>Clear</Button>
        {/if}
      </div>
    {/if}
  {/snippet}
</PageHeader>

<Tabs label="Playground" {tabs} active={tabs[VIEWS.findIndex((item) => item.key === view)]?.href} />

{#if view === 'realtime'}
  <RealtimeTrace />
{:else}
  {#if playground.history.storageNotice}
    <div class="replay-banner" data-testid="playground-storage-notice">
      <Callout tone="warning">
        {playground.history.storageNotice}
        {#snippet actions()}
          <Button small variant="quiet" onclick={playground.history.dismissStorageNotice}>Dismiss</Button>
        {/snippet}
      </Callout>
    </div>
  {/if}
  {#if playground.viewMode === 'compare'}
    <PlaygroundCompareView {playground} />
  {:else}
    {#if playground.replayLoading}
      <div class="replay-banner">
        <Callout tone="info">
          Loading redacted payload from request <code class="mono">{playground.replayRequestId}</code>…
        </Callout>
      </div>
    {:else if playground.replayError}
      <div class="replay-banner">
        <Callout tone="warning">{playground.replayError}</Callout>
      </div>
    {:else if playground.replayLoaded && playground.replayRequestId}
      <div class="replay-banner">
        <Callout tone="info">
          Loaded redacted payload from request
          <a class="mono" href={resolve(`requests/${encodeURIComponent(playground.replayRequestId)}`)}>
            {playground.replayRequestId}
          </a>.
        </Callout>
      </div>
    {/if}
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
{/if}

{#if playground.history.recentsOpen}
  <PlaygroundRecentsDrawer
    history={playground.history}
    disabled={playground.running || playground.compare.running}
    onClose={() => (playground.history.recentsOpen = false)}
  />
{/if}

{#if playground.exportOpen}
  <PlaygroundExportDialog {playground} onClose={() => (playground.exportOpen = false)} />
{/if}

{#if playground.promptLibrary.saveOpen}
  <PlaygroundSavePromptDialog {playground} onClose={() => (playground.promptLibrary.saveOpen = false)} />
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
  .surface-select-inline :global(select) {
    border: 0;
    background: transparent;
    padding: 0.125rem 0.25rem;
    font-weight: 600;
    color: var(--foreground);
  }
  .replay-banner {
    margin-bottom: var(--space);
  }
  .playground-grid {
    display: grid;
    grid-template-columns: minmax(0, 0.9fr) minmax(0, 1.1fr);
    gap: var(--space);
    align-items: start;
  }
  @media (min-width: 64.001rem) {
    .playground-grid > :global(.composer) {
      position: sticky;
      top: 1.5rem;
      max-height: max(20rem, calc(100dvh - 10.5rem));
    }
  }
  @media (max-width: 64rem) {
    .playground-grid {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
