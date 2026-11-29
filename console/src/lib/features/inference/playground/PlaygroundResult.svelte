<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { formatInteger, stateTitle } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import OperationResult from './OperationResult.svelte';
  import type { PlaygroundState } from './playgroundState.svelte';

  type Fact = { term: string; value: string; code?: boolean };

  let { playground }: { playground: PlaygroundState } = $props();

  const response = $derived(playground.mutation.data);
  const hasResultContent = $derived(
    Boolean(
      response?.refusal ||
      response?.output_text ||
      response?.tool_calls?.length ||
      response?.response !== undefined ||
      (response?.structured_output !== undefined &&
        response?.structured_output !== null)
    )
  );
  const usageFacts = (
    term: string,
    count: number | null | undefined
  ): Fact => ({ term, value: formatInteger(count) });
</script>

{#snippet block(title: string, value: string, testId?: string)}
  <div class="output">
    <div class="output-head">
      <h3>{title}</h3>
      <CopyButton
        {value}
        ariaLabel={`Copy ${title.toLowerCase()}`}
        class="button button-quiet button-sm"
      />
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

<section class="card result" aria-labelledby="result-title" aria-live="polite">
  <div class="result-heading">
    <h2 id="result-title">Result</h2>
    {#if response && !playground.mutation.isPending}<span class="badge success">
        {response.latency_ms} ms
      </span>{/if}
  </div>
  {#if playground.streaming || playground.streamText || playground.streamDone || playground.streamProblem}
    {#if playground.streamProblem}
      <Callout tone="danger">{playground.streamProblem}</Callout>
    {/if}
    {#if playground.streamText}
      {@render block('Frames', playground.streamText, 'stream-frames')}
    {/if}
    {#if playground.streaming}
      {#if playground.streamText}
        <p class="inline-status" role="status">Streaming response…</p>
      {:else}
        <Skeleton label="Streaming response…" />
      {/if}
    {/if}
    {#if playground.streamDone}
      {@const { id, model, usage } = playground.streamDone}
      {@render facts([
        { term: 'Response ID', value: id ?? 'Not reported', code: true },
        { term: 'Route', value: model ?? 'Not reported' },
        usageFacts('Input tokens', usage?.input_tokens),
        usageFacts('Output tokens', usage?.output_tokens),
        usageFacts('Total tokens', usage?.total_tokens)
      ])}
    {/if}
  {:else if playground.mutation.isPending}
    <Skeleton label="Waiting for the route…" />
  {:else if playground.mutation.isError}
    <Callout tone="danger">
      {errorMessage(
        playground.mutation.error,
        'The playground request failed.'
      )}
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
      <EmptyState title="No content returned">
        The route answered without text, a tool call, or structured output. The
        finish reason below says why.
      </EmptyState>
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
      {@render block(
        'Tool calls',
        JSON.stringify(response.tool_calls, null, 2)
      )}
    {/if}
    {#if response.structured_output !== undefined && response.structured_output !== null}
      {@render block(
        'Structured output',
        JSON.stringify(response.structured_output, null, 2)
      )}
    {/if}
    {@render facts([
      { term: 'Response ID', value: response.id, code: true },
      { term: 'Route', value: response.model },
      {
        term: 'Provider model',
        value: response.provider_model ?? 'Not reported'
      },
      {
        term: 'Finish reason',
        value: response.finish_reason
          ? stateTitle(response.finish_reason)
          : 'Not reported'
      },
      usageFacts('Input tokens', response.usage?.input_tokens),
      usageFacts('Cached input tokens', response.usage?.cached_input_tokens),
      usageFacts('Output tokens', response.usage?.output_tokens),
      usageFacts('Reasoning tokens', response.usage?.reasoning_tokens),
      usageFacts('Total tokens', response.usage?.total_tokens)
    ])}
  {:else}
    <EmptyState title="Ready to test">
      Choose a mode, enter an active route slug, and run an ephemeral request.
    </EmptyState>
  {/if}
</section>

<style>
  .result {
    display: grid;
    min-width: 0;
    gap: var(--space);
    padding: var(--pad-card);
  }
  .result-heading,
  .output-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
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
  h3 {
    font-size: var(--text-body-sm);
    font-weight: 600;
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
