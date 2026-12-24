<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { formatCost, formatInteger, stateTitle } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import OperationResult from './OperationResult.svelte';
  import type { PlaygroundState } from './playgroundState.svelte';

  type Fact = { term: string; value: string; code?: boolean };

  let { playground }: { playground: PlaygroundState } = $props();
  let showRawFrames = $state(false);

  const response = $derived(playground.mutation.data);
  const hasResultContent = $derived(
    Boolean(
      response?.refusal ||
      response?.output_text ||
      response?.tool_calls?.length ||
      response?.response !== undefined ||
      (response?.structured_output !== undefined && response?.structured_output !== null)
    )
  );
  const usageFacts = (term: string, count: number | null | undefined): Fact => ({ term, value: formatInteger(count) });
  const formatMs = (value: number | null | undefined): string =>
    value === null || value === undefined ? '—' : `${formatInteger(value)} ms`;

  const metrics = $derived.by(() => {
    if (playground.streamDone) {
      const done = playground.streamDone;
      return {
        ttftMs: done.ttft_ms ?? null,
        latencyMs: done.latency_ms ?? null,
        totalTokens: done.usage?.total_tokens ?? null,
        cost: formatCost(done.estimated_cost, done.currency ?? 'USD')
      };
    }
    if (response && !playground.mutation.isPending) {
      return {
        ttftMs: response.ttft_ms ?? null,
        latencyMs: response.latency_ms,
        totalTokens: response.usage?.total_tokens ?? null,
        cost: formatCost(response.estimated_cost, response.currency ?? 'USD')
      };
    }
    return null;
  });
</script>

{#snippet block(title: string, value: string, testId?: string)}
  <div class="output">
    <div class="output-head">
      <h3>{title}</h3>
      <CopyButton {value} ariaLabel={`Copy ${title.toLowerCase()}`} class="button button-quiet button-sm" />
    </div>
    <pre class="code-block" data-testid={testId}>{value}</pre>
  </div>
{/snippet}

{#snippet facts(items: Fact[])}
  <dl>
    {#each items as item (item.term)}
      <div>
        <dt>{item.term}</dt>
        <dd class={{ mono: item.code }}>{item.value}</dd>
      </div>
    {/each}
  </dl>
{/snippet}

<section class="card result stack" aria-labelledby="result-title" aria-live="polite">
  <div class="result-heading">
    <h2 id="result-title">Result</h2>
    <div class="result-heading-controls">
      {#if playground.hasStream}
        <label class="raw-toggle">
          <input type="checkbox" bind:checked={showRawFrames} />
          <span>Raw frames</span>
        </label>
      {/if}
      {#if metrics && metrics.latencyMs !== null}
        <span class="badge success">{formatInteger(metrics.latencyMs)} ms</span>
      {/if}
    </div>
  </div>

  {#if metrics}
    <div class="metrics-bar mono" data-testid="result-metrics-bar">
      <span>TTFT {formatMs(metrics.ttftMs)}</span>
      <span>Latency {formatMs(metrics.latencyMs)}</span>
      <span>Tokens {formatInteger(metrics.totalTokens)}</span>
      <span>{metrics.cost}</span>
    </div>
  {/if}

  {#if playground.hasStream}
    {#if playground.streamProblem}
      <Callout tone="danger">{playground.streamProblem}</Callout>
    {/if}
    {#if showRawFrames}
      {#if playground.streamText}
        {@render block('Frames', playground.streamText, 'stream-frames')}
      {/if}
    {:else if playground.streamAssistantText}
      {@render block('Text', playground.streamAssistantText, 'stream-text')}
    {:else if playground.streamText && !playground.streaming}
      {@render block('Frames', playground.streamText, 'stream-frames')}
    {/if}
    {#if playground.streaming}
      {#if playground.streamAssistantText || playground.streamText}
        <p class="inline-status" role="status">Streaming response…</p>
      {:else}
        <Skeleton label="Streaming response…" />
      {/if}
    {/if}
    {#if playground.streamDone}
      {@const done = playground.streamDone}
      {@render facts([
        { term: 'Response ID', value: done.id ?? 'Not reported', code: true },
        { term: 'Route', value: done.model ?? 'Not reported' },
        { term: 'Provider model', value: done.provider_model ?? 'Not reported' },
        { term: 'Finish reason', value: done.finish_reason ? stateTitle(done.finish_reason) : 'Not reported' },
        { term: 'TTFT', value: formatMs(done.ttft_ms) },
        { term: 'Latency', value: formatMs(done.latency_ms) },
        { term: 'Estimated cost', value: formatCost(done.estimated_cost, done.currency ?? 'USD') },
        usageFacts('Input tokens', done.usage?.input_tokens),
        usageFacts('Output tokens', done.usage?.output_tokens),
        usageFacts('Total tokens', done.usage?.total_tokens)
      ])}
    {/if}
  {:else if playground.mutation.isPending}
    <Skeleton label="Waiting for the route…" />
  {:else if playground.mutation.isError}
    <Callout tone="danger">
      {errorMessage(playground.mutation.error, 'The playground request failed.')}
    </Callout>
  {:else if response}
    {#if response.refusal}
      <div role="alert">
        <Callout tone="warning" title="The model refused this request">
          <p>{response.refusal}</p>
        </Callout>
      </div>
    {/if}
    {#if !hasResultContent}
      <EmptyState title="No content returned" />
    {/if}
    {#if response.response !== undefined}
      <OperationResult
        operation={playground.completedRequest?.operation ?? 'generation'}
        response={response.response}
        responseRaw={response.response_raw}
        request={playground.completedRequest?.request}
      />
    {/if}
    {#if response.output_text}
      {@render block('Text', response.output_text)}
    {/if}
    {#if response.tool_calls?.length}
      {@render block('Tool calls', JSON.stringify(response.tool_calls, null, 2))}
    {/if}
    {#if response.structured_output !== undefined && response.structured_output !== null}
      {@render block('Structured output', JSON.stringify(response.structured_output, null, 2))}
    {/if}
    {@render facts([
      { term: 'Response ID', value: response.id, code: true },
      { term: 'Route', value: response.model },
      { term: 'Provider model', value: response.provider_model ?? 'Not reported' },
      { term: 'Finish reason', value: response.finish_reason ? stateTitle(response.finish_reason) : 'Not reported' },
      { term: 'TTFT', value: formatMs(response.ttft_ms) },
      { term: 'Estimated cost', value: formatCost(response.estimated_cost, response.currency ?? 'USD') },
      usageFacts('Input tokens', response.usage?.input_tokens),
      usageFacts('Cached input tokens', response.usage?.cached_input_tokens),
      usageFacts('Output tokens', response.usage?.output_tokens),
      usageFacts('Reasoning tokens', response.usage?.reasoning_tokens),
      usageFacts('Total tokens', response.usage?.total_tokens)
    ])}
  {:else}
    <EmptyState title="Ready to test" />
  {/if}
</section>

<style>
  .result {
    min-width: 0;
    padding: var(--pad-card);
  }
  .result-heading,
  .output-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
  }
  .result-heading-controls {
    display: flex;
    align-items: center;
    gap: 0.75rem;
  }
  .raw-toggle {
    display: inline-flex;
    align-items: center;
    gap: 0.35rem;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    cursor: pointer;
    user-select: none;
  }
  .metrics-bar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem 1rem;
    padding: 0.5rem 0.75rem;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    font-variant-numeric: tabular-nums;
  }
  h2 {
    font-size: var(--text-body);
    font-weight: 600;
  }
  .output {
    min-width: 0;
  }
  .output-head {
    margin-bottom: 0.5rem;
  }
  pre {
    max-height: 28rem;
  }
  dl {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 0.75rem;
    padding-top: var(--space);
    border-top: 1px solid var(--border-hairline);
  }
  dt {
    color: var(--foreground-muted);
    font-size: var(--text-control-sm);
  }
  dd {
    overflow-wrap: anywhere;
    font-variant-numeric: tabular-nums;
  }
  @media (max-width: 40rem) {
    dl {
      grid-template-columns: 1fr;
    }
  }
</style>
