<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import TruncatedValue from '#lib/components/TruncatedValue.svelte';
  import { focusAfterRemoval, handoffFocusOnUnmount, restoreFocusAfterUnmount } from '#lib/a11y/focusHandoff.js';
  import { formatCost, formatInteger } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import type { CompareLane } from './compareState.svelte';
  import PlaygroundPresetBar from './PlaygroundPresetBar.svelte';
  import PlaygroundPromptBar from './PlaygroundPromptBar.svelte';
  import PlaygroundVariablesPanel from './PlaygroundVariablesPanel.svelte';
  import type { PlaygroundState } from './playgroundState.svelte';

  let { playground }: { playground: PlaygroundState } = $props();

  const id = $props.id();
  const compare = $derived(playground.compare);
  const routes = $derived(playground.routes.data ?? []);
  const laneCount = $derived(compare.lanes.length);
  const hasMessages = $derived(compare.lanes.some((lane) => lane.messages.length > 0));
  const routeNoun = $derived(`${laneCount} ${laneCount === 1 ? 'route' : 'routes'}`);
  const promptAriaLabel = $derived(hasMessages ? 'Follow-up message' : 'Comparison prompt');
  const promptPlaceholder = $derived(
    hasMessages ? `Send a follow-up message to all ${routeNoun}…` : `Send a prompt to all ${routeNoun}…`
  );

  function submitShortcut(event: KeyboardEvent) {
    if (event.key !== 'Enter' || !(event.metaKey || event.ctrlKey)) return;
    event.preventDefault();
    if (compare.running) return;
    (event.currentTarget as HTMLTextAreaElement).form?.requestSubmit();
  }

  let workbenchEl = $state<HTMLDivElement>();
  let settingsRailEl = $state<HTMLElement>();
  let lanesGridEl = $state<HTMLDivElement>();

  function setSettingsCollapsed(collapsed: boolean, origin?: Element | null) {
    compare.settingsCollapsed = collapsed;
    const selector = collapsed ? '[data-settings-toggle="expand"]' : '[data-settings-toggle="collapse"]';
    void restoreFocusAfterUnmount(() => workbenchEl?.querySelector<HTMLButtonElement>(selector), {
      origin,
      preventScroll: true
    });
  }

  function removeLane(laneId: string, index: number, origin?: Element | null) {
    compare.removeLane(laneId);
    void focusAfterRemoval({
      index,
      origin,
      getItems: () => lanesGridEl?.querySelectorAll<HTMLButtonElement>('[data-remove-lane]'),
      fallback: [
        () => lanesGridEl?.querySelector<HTMLInputElement>('.lane-route-input'),
        () => workbenchEl?.querySelector<HTMLTextAreaElement>('.followup-input')
      ]
    });
  }

  function isBestTtft(lane: CompareLane): boolean {
    return compare.bestTtft !== null && lane.ttftMs !== null && lane.ttftMs === compare.bestTtft;
  }

  function isBestLatency(lane: CompareLane): boolean {
    return compare.bestLatency !== null && lane.latencyMs !== null && lane.latencyMs === compare.bestLatency;
  }

  function isBestCost(lane: CompareLane): boolean {
    return (
      compare.bestCost !== null &&
      lane.estimatedCost !== null &&
      Number.isFinite(Number(lane.estimatedCost)) &&
      Number(lane.estimatedCost) === compare.bestCost
    );
  }

  function formatMs(value: number | null): string {
    return value === null ? '—' : `${formatInteger(value)} ms`;
  }

  const lifecycleStatus = $derived.by(() => {
    const runningCount = compare.lanes.filter((lane) => lane.running).length;
    const completedCount = compare.lanes.filter((lane) => !lane.running && !lane.error && lane.hasMetrics).length;
    const failedCount = compare.lanes.filter((lane) => !lane.running && Boolean(lane.error)).length;
    const total = runningCount + completedCount + failedCount;

    if (runningCount > 0) {
      if (completedCount === 0) return 'Comparing routes…';
      return `${completedCount} of ${total} routes complete.`;
    }
    if (completedCount > 0) {
      if (failedCount > 0) return `${completedCount} of ${total} routes complete.`;
      return completedCount === 1
        ? 'Comparison complete. 1 route finished.'
        : `Comparison complete. All ${completedCount} routes finished.`;
    }
    return '';
  });
</script>

<datalist id="compare-routes-list">
  {#each routes as route (route.id)}
    <option value={route.slug}></option>
  {/each}
</datalist>

<div class="compare-workbench" class:rail-collapsed={compare.settingsCollapsed} bind:this={workbenchEl}>
  {#if compare.settingsCollapsed}
    <aside class="card settings-rail collapsed" aria-label="Shared settings">
      <Button
        variant="quiet"
        icon
        small
        data-settings-toggle="expand"
        aria-label="Expand shared settings"
        title="Expand shared settings"
        onclick={(event) => setSettingsCollapsed(false, event.currentTarget)}
      >
        <NavIcon name="sidebar" size={16} />
      </Button>
    </aside>
  {:else}
    <aside class="card settings-rail" aria-label="Shared settings" bind:this={settingsRailEl}>
      <div class="rail-head">
        <h2>Shared settings</h2>
        <Button
          variant="quiet"
          icon
          small
          data-settings-toggle="collapse"
          aria-label="Collapse shared settings"
          title="Collapse shared settings"
          onclick={(event) => setSettingsCollapsed(true, event.currentTarget)}
        >
          <NavIcon name="back" size={15} />
        </Button>
      </div>

      {#if playground.promptLibrary}
        <PlaygroundPromptBar promptLibrary={playground.promptLibrary} compact disabled={compare.running} />
      {/if}
      {#if playground.history}
        <PlaygroundPresetBar history={playground.history} compact disabled={compare.running} />
      {/if}

      <TextareaField
        label="System prompt"
        bind:value={playground.systemPrompt}
        rows={3}
        placeholder="You are a concise support engineer."
      />

      {#if playground.promptLibrary}
        <PlaygroundVariablesPanel promptLibrary={playground.promptLibrary} compact disabled={compare.running} />
      {/if}

      <div class="param-pair">
        <InputField
          label="Temperature"
          bind:value={playground.temperature}
          inputmode="decimal"
          autocomplete="off"
          placeholder="Default"
        />
        <InputField
          label="Top P"
          bind:value={playground.topP}
          inputmode="decimal"
          autocomplete="off"
          placeholder="Default"
        />
      </div>

      <InputField
        label="Max output tokens"
        bind:value={playground.maxOutputTokens}
        inputmode="numeric"
        autocomplete="off"
        placeholder="Default"
      />

      <CheckField label="Stream the response" bind:checked={compare.streamEnabled} disabled={compare.running} />

      {#if compare.canAddLane}
        <div
          class="rail-footer"
          use:handoffFocusOnUnmount={{
            container: () => settingsRailEl,
            target: () => {
              const inputs = lanesGridEl?.querySelectorAll<HTMLInputElement>('.lane-route-input');
              return inputs?.length ? inputs[inputs.length - 1] : null;
            }
          }}
        >
          <Button small onclick={() => compare.addLane('')}>
            <NavIcon name="plus" size={14} />
            Add route ({laneCount}/3)
          </Button>
        </div>
      {/if}
    </aside>
  {/if}

  <section class="compare-main" aria-label="Route comparison lanes">
    <QueryView
      query={playground.routes}
      loading="Loading active routes…"
      failure={`${errorMessage(playground.routes.error, 'Active routes could not be loaded.')} You can still enter a route slug.`}
      retryLabel="Retry routes"
      compact
    >
      {#if playground.routes.data?.length === 0}
        <small>No active routes are available. Activate a route to get started.</small>
      {/if}
    </QueryView>

    <p class="sr-only" role="status" aria-atomic="true">{lifecycleStatus}</p>
    <div class="lanes-grid" style:--lane-count={laneCount} bind:this={lanesGridEl}>
      {#each compare.lanes as lane, index (lane.id)}
        <article class="card lane-card" data-testid={`compare-lane-${index}`}>
          <header class="lane-header">
            <div class="lane-route-row">
              <input
                class="lane-route-input mono"
                aria-label={`Lane ${index + 1} route slug`}
                title={lane.model || undefined}
                bind:value={lane.model}
                list="compare-routes-list"
                autocomplete="off"
                placeholder="Select route slug…"
                disabled={lane.running}
              />
              {#if laneCount > 1 && !lane.running}
                <Button
                  variant="quiet"
                  icon
                  small
                  data-remove-lane
                  aria-label={`Remove lane ${index + 1}`}
                  onclick={(event) => removeLane(lane.id, index, event.currentTarget)}
                >
                  <NavIcon name="close" size={14} />
                </Button>
              {/if}
            </div>

            <div class="lane-subrow">
              {#if lane.providerModel}
                <TruncatedValue
                  value={lane.providerModel}
                  label={`Lane ${index + 1} provider model`}
                  mono
                  ellipsis
                  class="lane-model"
                />
              {:else}
                <span class="lane-model mono">
                  {lane.model.trim() ? 'Ready' : 'No route selected'}
                </span>
              {/if}
              <div class="lane-controls">
                {#if lane.running}
                  <Button small aria-label={`Cancel lane ${index + 1}`} onclick={lane.cancel}>Cancel</Button>
                {/if}
                <label class="raw-switch">
                  <input type="checkbox" bind:checked={lane.showRawFrames} />
                  <span>Raw frames</span>
                </label>
              </div>
            </div>
          </header>

          <!-- svelte-ignore a11y_no_noninteractive_tabindex (Keyboard focus enables scrolling overflowed conversation threads.) -->
          <div class="lane-thread" role="region" aria-label={`Lane ${index + 1} conversation thread`} tabindex="0">
            {#if lane.messages.length === 0 && !lane.running && !lane.error}
              <p class="empty-thread">Send a prompt below to compare this route.</p>
            {:else}
              {#each lane.messages as msg, msgIndex (msgIndex)}
                <div class="turn" class:turn-divider={msg.role === 'user' && msgIndex > 0}>
                  <span class="turn-role">{msg.role === 'user' ? 'User' : 'Assistant'}</span>
                  {#if msg.role === 'user'}
                    <div class="user-bubble">{msg.content}</div>
                  {:else}
                    <div class="assistant-text">{msg.content}</div>
                  {/if}
                </div>
              {/each}
            {/if}

            {#if lane.showRawFrames && lane.execution.streamText}
              <div class="turn">
                <span class="turn-role">Raw frames</span>
                <CodeBlock
                  label={`Lane ${index + 1} raw frames`}
                  maxHeight="14rem"
                  class="raw-frames"
                  data-testid={`compare-lane-${index}-raw-frames`}
                >
                  {lane.execution.streamText}
                </CodeBlock>
              </div>
            {:else if lane.execution.streaming}
              <div class="turn">
                <span class="turn-role">Assistant</span>
                {#if lane.execution.streamAssistantText}
                  <div class="assistant-text streaming">{lane.execution.streamAssistantText}</div>
                {:else}
                  <div aria-hidden="true">
                    <Skeleton label="Streaming response…" />
                  </div>
                {/if}
              </div>
            {:else if lane.execution.mutation.isPending}
              <div aria-hidden="true">
                <Skeleton label="Waiting for the route…" />
              </div>
            {/if}

            {#if lane.error}
              {#if lane.failedPrompt && !lane.running}
                <Callout tone="danger">
                  {lane.error}
                  {#snippet actions()}
                    <Button small srContext={`lane ${index + 1}`} onclick={() => compare.retryLane(lane.id)}>
                      Retry
                    </Button>
                  {/snippet}
                </Callout>
              {:else}
                <Callout tone="danger">{lane.error}</Callout>
              {/if}
            {/if}
          </div>

          <footer class="lane-footer mono">
            <span class="metric" class:metric-best={isBestTtft(lane)}>
              TTFT {formatMs(lane.ttftMs)}{#if isBestTtft(lane)}
                <span class="metric-best-cue">Fastest</span>{/if}
            </span>
            <span class="metric" class:metric-best={isBestLatency(lane)}>
              Latency {formatMs(lane.latencyMs)}{#if isBestLatency(lane)}
                <span class="metric-best-cue">Fastest</span>{/if}
            </span>
            <span class="metric">
              Tokens {lane.usage ? formatInteger(lane.usage.total_tokens) : '—'}
            </span>
            <span class="metric" class:metric-best={isBestCost(lane)}>
              {#if lane.hasMetrics}
                {formatCost(lane.estimatedCost, lane.currency ?? 'USD')}
              {:else}
                —
              {/if}{#if isBestCost(lane)}
                <span class="metric-best-cue">Cheapest</span>{/if}
            </span>
          </footer>
        </article>
      {/each}
    </div>

    <FieldError id={`${id}-error`} message={compare.validationError} />

    <form class="card followup-bar" onsubmit={compare.submit}>
      <TextareaField
        inline
        class="followup-input"
        rows={2}
        label={promptAriaLabel}
        aria-invalid={compare.validationError ? 'true' : undefined}
        aria-describedby={compare.validationError ? `${id}-error` : undefined}
        bind:value={compare.followUpInput}
        placeholder={promptPlaceholder}
        onkeydown={submitShortcut}
      />
      {#if compare.running}
        <Button onclick={compare.cancelAll}>Cancel all</Button>
      {/if}
      <Button variant="primary" type="submit" busy={compare.running} disabled={compare.running}>
        {compare.running ? 'Running…' : 'Run test'}
      </Button>
    </form>
  </section>
</div>

<style>
  .compare-workbench {
    display: grid;
    grid-template-columns: 15.5rem minmax(0, 1fr);
    gap: var(--space);
    margin-top: var(--space);
    align-items: start;
  }

  .compare-workbench.rail-collapsed {
    grid-template-columns: auto minmax(0, 1fr);
  }

  .settings-rail {
    display: grid;
    gap: 0.875rem;
    padding: 1rem;
    min-width: 0;
  }

  .settings-rail.collapsed {
    padding: 0.5rem;
    justify-items: center;
  }

  .rail-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }

  .param-pair {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 0.5rem;
  }

  .rail-footer {
    padding-top: 0.5rem;
    border-top: 1px solid var(--border-hairline);
  }

  .compare-main {
    display: flex;
    flex-direction: column;
    gap: var(--space);
    min-width: 0;
  }

  .lanes-grid {
    display: grid;
    --lane-count: 2;
    grid-template-columns: repeat(var(--lane-count), minmax(0, 1fr));
    gap: var(--space);
    min-width: 0;
  }

  .lane-card {
    display: flex;
    flex-direction: column;
    min-height: 28rem;
    max-height: 40rem;
    overflow: hidden;
  }

  .lane-header {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
    padding: 0.625rem 0.875rem;
    border-bottom: 1px solid var(--border-hairline);
    background: var(--surface);
  }

  .lane-route-row {
    display: flex;
    align-items: center;
    gap: 0.25rem;
    min-width: 0;
  }

  .lane-subrow {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    min-width: 0;
  }

  .lane-route-input {
    width: 100%;
    min-width: 0;
    padding: 0.15rem 0.375rem;
    border: 1px solid transparent;
    border-radius: var(--radius-field);
    background: transparent;
    color: var(--foreground);
    font-size: var(--text-body-sm);
    font-weight: 600;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .lane-route-input:hover,
  .lane-route-input:focus {
    border-color: var(--border);
    background: var(--field);
  }

  .lane-subrow :global(.lane-model) {
    padding-left: 0.375rem;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .lane-controls {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    flex-shrink: 0;
  }

  .raw-switch {
    display: inline-flex;
    align-items: center;
    gap: 0.35rem;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    cursor: pointer;
    user-select: none;
    white-space: nowrap;
  }

  .lane-thread {
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    gap: 0.875rem;
    padding: 0.875rem;
    overflow-y: auto;
    min-height: 0;
  }

  .lane-thread:focus-visible {
    outline: 2px solid var(--focus);
    outline-offset: -2px;
  }

  .empty-thread {
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
    margin: 0;
  }

  .turn {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
  }

  .turn-divider {
    padding-top: 0.75rem;
    border-top: 1px solid var(--border-hairline);
  }

  .turn-role {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    font-weight: 500;
  }

  .user-bubble {
    padding: 0.5rem 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
    font-size: var(--text-body-sm);
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }

  .assistant-text {
    font-size: var(--text-body-sm);
    line-height: 1.55;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }

  .turn :global(.raw-frames) {
    margin: 0;
    font-size: var(--text-caption);
  }

  .lane-footer {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.375rem 0.5rem;
    padding: 0.5rem 0.875rem;
    border-top: 1px solid var(--border-hairline);
    background: var(--surface-subtle);
    font-size: var(--text-caption);
    font-variant-numeric: tabular-nums;
  }

  .metric {
    color: var(--foreground-muted);
    white-space: nowrap;
  }

  .metric-best {
    display: inline-flex;
    align-items: center;
    gap: 0.3rem;
    padding: 0.1rem 0.45rem;
    border: 1px solid color-mix(in srgb, var(--success) 45%, transparent);
    border-radius: var(--radius-pill);
    background: var(--success-soft);
    color: var(--success);
    font-weight: 600;
  }

  .metric-best-cue {
    font-size: 0.6875rem;
    font-weight: 600;
    letter-spacing: 0.02em;
    text-transform: uppercase;
  }

  .followup-bar {
    display: flex;
    align-items: flex-end;
    gap: 0.5rem;
    padding: 0.5rem 0.625rem;
  }

  .followup-bar :global(.followup-input) {
    flex: 1 1 auto;
    min-width: 0;
    min-height: 2.75rem;
    max-height: 12rem;
    border: 0;
    background: transparent;
    padding: 0.375rem 0.5rem;
    color: var(--foreground);
    font-family: inherit;
    font-size: var(--text-body-sm);
    line-height: 1.45;
    resize: vertical;
  }

  .followup-bar :global(.followup-input:focus-visible) {
    outline: 2px solid var(--focus);
    outline-offset: -1px;
    border-radius: var(--radius-field);
  }

  @media (max-width: 72rem) {
    .compare-workbench {
      grid-template-columns: minmax(0, 1fr);
    }
    .lanes-grid {
      grid-template-columns: repeat(auto-fit, minmax(min(100%, 19rem), 1fr));
    }
  }
</style>
