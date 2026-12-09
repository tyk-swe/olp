<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { stateTitle } from '#lib/format.js';
  import PublicKeyField from './PublicKeyField.svelte';
  import {
    nativeChatRequest,
    nextTurn,
    recoverTurn,
    streamTurn,
    submissionID,
    unaryTurn,
    type ReadyTurn
  } from './browserContinuation';
  import { usePublicClientAction } from './usePublicClientAction.svelte';

  let { route, requestText }: { route: string; requestText: string } = $props();
  let key = $state('');
  const client = usePublicClientAction('The public inference request could not be completed.', () => {
    key = '';
  });
  let turns = $state<ReadyTurn[]>([]);
  let activeIndex = $state(0);
  let results = $state<string[]>([]);
  let pending = $state<{ submission: string; request: ReadyTurn['request'] } | null>(null);

  const active = $derived(turns[activeIndex]);
  const calls = $derived(active?.assistant.tool_calls ?? []);

  function reset() {
    client.reset();
    pending = null;
    turns = [];
    results = [];
    activeIndex = 0;
  }

  function addTurn(turn: ReadyTurn) {
    turns = [...turns, turn];
    activeIndex = turns.length - 1;
    results = turn.assistant.tool_calls?.map(() => '') ?? [];
    pending = null;
  }

  async function runTurn(
    built: ReturnType<typeof nativeChatRequest>,
    actionKey: 'first' | 'next',
    send: (request: ReadyTurn['request'], submission: string, signal: AbortSignal) => Promise<ReadyTurn>
  ) {
    if (!built.ok) {
      client.refuse(built.error);
      return;
    }
    const request = built.value;
    const submission = submissionID();
    pending = { submission, request };
    await client.run((signal) => send(request, submission, signal), addTurn, actionKey);
  }

  async function begin() {
    if (client.busy) return;
    reset();
    await runTurn(nativeChatRequest(requestText, route), 'first', (request, submission, signal) =>
      streamTurn(key, request, submission, signal)
    );
  }

  async function continueWithResults() {
    if (client.busy || !active || !calls.length) return;
    const handle = active.handle;
    await runTurn(
      nextTurn(
        active,
        calls.map((call, index) => ({ tool_call_id: call.id, content: results[index] ?? '' }))
      ),
      'next',
      (request, submission, signal) => unaryTurn(key, request, submission, handle, signal)
    );
  }

  async function recover() {
    if (client.busy || !pending) return;
    const pendingTurn = pending;
    await client.run(
      (signal) => recoverTurn(key, pendingTurn.submission, pendingTurn.request, signal),
      addTurn,
      'recover'
    );
  }

  function select(index: number) {
    activeIndex = index;
    results = turns[index]?.assistant.tool_calls?.map(() => '') ?? [];
    client.clearError();
  }
</script>

<section class="card stack-card" aria-labelledby="strict-client-heading">
  <h2 id="strict-client-heading">Complete a strict tool interaction</h2>
  <p class="section-help">
    Uses the versioned OpenAI Chat to Anthropic tool continuation contract through the public inference API. It keeps
    the request and ordered observations in this tab, waits for encrypted state to be ready, and sends one result for
    each tool call. It never runs tools for you.
  </p>
  <PublicKeyField
    label="Inference API key with provider-state permission"
    help="Use a key allowed for this route with inference and provider-state permission. It stays in this tab and is sent only to the same-origin public API."
    bind:value={key}
  />
  <p class="section-help">
    The Advanced request JSON above is the complete native Chat request. Its model must be empty or name <code>
      {route}
    </code>. The first turn streams, and later tool results use the exact retained history and prior handle.
  </p>
  <div class="form-actions">
    <Button variant="primary" onclick={begin} busy={client.key === 'first'} disabled={client.busy || !key || !route}>
      {client.key === 'first' ? 'Waiting for ready continuation…' : 'Run strict first turn'}
    </Button>
    {#if client.busy}<Button onclick={client.cancel}>Cancel delivery</Button>{/if}
    {#if turns.length || pending}<Button variant="quiet" onclick={reset}>Clear interaction</Button>{/if}
  </div>
  <FormErrorSummary message={client.error} />
  {#if pending && !client.busy}
    <div role="status">
      <Callout tone="warning">
        The request may have reached the provider. Recover the same submission to check for a committed delivery.
        Starting a new one would be new inference.
        {#snippet actions()}
          <Button small onclick={recover} disabled={!key}>Recover committed delivery</Button>
        {/snippet}
      </Callout>
    </div>
  {/if}
  {#if turns.length > 1}
    <div class="branches" aria-label="Ready continuation branches">
      {#each turns as turn, index (turn.submission)}
        <Button small aria-pressed={activeIndex === index} onclick={() => select(index)}>
          Turn {index + 1}{turn.assistant.tool_calls?.length ? ' · tools' : ' · final'}
        </Button>
      {/each}
    </div>
  {/if}
  {#if active}
    <Callout tone="success" title="Recoverable continuation ready">
      Tool actions became available after the encrypted state commit.
    </Callout>
    {#if active.observations.length}
      <div class="group">
        <h3>Ordered client observations</h3>
        <ol>
          {#each active.observations as observation, index (index)}
            <li>
              <strong>
                {stateTitle(observation.type)} · {observation.phase}
              </strong>
              {#if observation.type === 'thinking' || observation.type === 'redacted_thinking'}
                <span> Opaque reasoning dependency retained, content hidden. </span>
              {:else if observation.type === 'text' && observation.text}
                <span>{observation.text}</span>
              {:else if observation.type === 'tool_use' && observation.name}
                <span>{observation.name}</span>
              {/if}
            </li>
          {/each}
        </ol>
      </div>
    {/if}
    <div class="group">
      <h3>Assistant text</h3>
      <pre class="code-block">{active.assistant.content || 'No ordinary text'}</pre>
      <p class="section-help">Finish reason: {active.finish}</p>
      {#if active.nativeUsageRaw}
        <details>
          <summary>Native provider usage categories</summary>
          <pre class="code-block">{active.nativeUsageRaw}</pre>
        </details>
      {/if}
    </div>
    {#if calls.length}
      <div class="group">
        <h3>Ready tool calls</h3>
        <p class="section-help">
          Results are paired with these calls in order. Changing a result creates a new continuation branch from this
          ready turn.
        </p>
        {#each calls as call, index (call.id)}
          <div class="tool-call">
            <strong>Call {index + 1} · {call.function.name}</strong>
            <details>
              <summary>Arguments</summary>
              <pre class="code-block">{call.function.arguments}</pre>
            </details>
            <TextareaField
              label={`Result for call ${index + 1}`}
              bind:value={results[index]}
              rows={3}
              spellcheck="false"
            />
          </div>
        {/each}
        <Button
          variant="primary"
          onclick={continueWithResults}
          busy={client.key === 'next'}
          disabled={client.busy || !key || results.some((value) => !value?.trim())}
        >
          {client.key === 'next' ? 'Submitting tool results…' : 'Submit ordered tool results'}
        </Button>
      </div>
    {/if}
  {/if}
</section>

<style>
  .branches {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
  }
  .branches :global(.button[aria-pressed='true']) {
    border-color: var(--foreground);
    background: var(--surface-selected);
  }
  .group {
    display: grid;
    min-width: 0;
    gap: 0.5rem;
    justify-items: start;
  }
  .group > * {
    max-width: 100%;
  }
  .group > pre,
  .group > details,
  .group > ol,
  .tool-call {
    justify-self: stretch;
  }
  h3 {
    font-size: var(--text-body-sm);
    font-weight: 600;
  }
  li {
    padding: 0.35rem 0;
    border-top: 1px solid var(--border-hairline);
  }
  li span {
    display: block;
    color: var(--foreground-muted);
    white-space: pre-wrap;
  }
  .tool-call {
    display: grid;
    gap: 0.5rem;
    padding: var(--space) 0;
    border-top: 1px solid var(--border-hairline);
  }
  summary {
    cursor: pointer;
  }
  pre {
    max-height: 20rem;
  }
</style>
