<script lang="ts">
  import { untrack } from 'svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { handoffFocusOnUnmount } from '#lib/a11y/focusHandoff.js';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { formatCost, formatInteger, stateLabel, stateTitle } from '#lib/format.js';
  import { abortError, errorMessage } from '#lib/management/http.js';
  import {
    createEvalDataset,
    createEvalDatasetItem,
    evalQueries,
    recordCreatedEvalDataset
  } from '#lib/features/agents/publications/evalApi.js';
  import OperationResult from './OperationResult.svelte';
  import type { PlaygroundToolExecution } from './api';
  import type { PlaygroundState } from './playgroundState.svelte';

  type Fact = { term: string; value: string; code?: boolean };

  let { playground }: { playground: PlaygroundState } = $props();
  let showRawFrames = $state(false);
  const queryClient = useQueryClient();
  const access = useRole();
  const saveDatasetPanelId = $props.id();
  let saveDatasetOpen = $state(false);
  let saveEpoch = 0;
  let initializedDatasetSelection = false;
  let inputDraft = $state('');
  let selectedDatasetId = $state('');
  let newDatasetName = $state('');
  let expectedOutputDraft = $state('');
  let savingDataset = $state(false);
  let saveDatasetError = $state('');

  const datasetProjectId = $derived(playground.evaluationContext?.projectId || undefined);
  const datasetsQuery = createQuery(() => ({
    ...evalQueries.datasets(datasetProjectId),
    enabled: saveDatasetOpen,
    notifyOnChangeProps: 'all'
  }));
  const datasets = $derived(saveDatasetOpen && !datasetsQuery.isError ? (datasetsQuery.data?.items ?? []) : []);
  const datasetLoadError = $derived(
    saveDatasetOpen && datasetsQuery.isError
      ? errorMessage(datasetsQuery.error, 'Failed to load evaluation datasets.')
      : ''
  );
  const displayedDatasetError = $derived(saveDatasetError || datasetLoadError);

  const response = $derived(playground.mutation.data);
  const toolExecutions = $derived<PlaygroundToolExecution[]>(
    playground.hasStream
      ? playground.streamToolExecutions?.length
        ? playground.streamToolExecutions
        : (playground.streamDone?.tool_executions ?? [])
      : (response?.tool_executions ?? [])
  );
  const manualToolCalls = $derived(
    toolExecutions.length
      ? []
      : ((playground.hasStream ? playground.streamDone?.tool_calls : response?.tool_calls) ?? [])
  );
  const pendingApprovalTools = $derived([
    ...new Set(
      toolExecutions
        .filter((exec) => exec.status === 'approval_required' || exec.requires_approval)
        .map((exec) => exec.tool_name)
    )
  ]);
  const hasResultContent = $derived(
    Boolean(
      response?.refusal ||
      response?.output_text ||
      response?.tool_calls?.length ||
      toolExecutions.length ||
      response?.response !== undefined ||
      (response?.structured_output !== undefined && response?.structured_output !== null)
    )
  );

  function executionTone(status: PlaygroundToolExecution['status']): 'success' | 'warning' | 'danger' | 'neutral' {
    switch (status) {
      case 'valid':
      case 'succeeded':
        return 'success';
      case 'invalid_arguments':
      case 'tool_error':
      case 'approval_required':
      case 'grant_required':
        return 'warning';
      case 'upstream_error':
      case 'unknown_tool':
        return 'danger';
      default:
        return 'neutral';
    }
  }

  function executionStatusLabel(status: PlaygroundToolExecution['status']): string {
    switch (status) {
      case 'pending':
        return 'Running…';
      case 'valid':
        return 'Arguments valid';
      case 'invalid_arguments':
        return 'Schema mismatch';
      case 'succeeded':
        return 'Succeeded';
      case 'tool_error':
        return 'Tool error';
      case 'upstream_error':
        return 'Upstream error';
      case 'approval_required':
        return 'Approval required';
      case 'grant_required':
        return 'Grant required';
      case 'unknown_tool':
        return 'Unknown tool';
      case 'not_executed':
        return 'Not executed';
      default:
        return status;
    }
  }
  const latencyMs = $derived(
    response && !playground.mutation.isPending
      ? response.latency_ms
      : playground.publicLatencyMs !== null && !playground.publicBusy
        ? playground.publicLatencyMs
        : null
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
  const lifecycleStatus = $derived.by(() => {
    if (playground.hasStream) {
      if (playground.streamProblem) return '';
      if (playground.streaming) return 'Streaming response…';
      if (playground.streamDone) return 'Streaming response complete.';
      return '';
    }
    if (playground.mutation.isPending || playground.mutation.isError) return '';
    if (response) {
      return hasResultContent ? 'Response complete.' : 'Response complete. No content returned.';
    }
    if (
      playground.publicMode === 'native' &&
      !playground.publicBusy &&
      !playground.publicError &&
      playground.nativeResult
    ) {
      return 'Native operation complete.';
    }
    if (
      playground.publicMode === 'audio' &&
      !playground.publicBusy &&
      !playground.publicError &&
      playground.audioResult
    ) {
      return 'Audio translation complete.';
    }
    return '';
  });

  const savableOutput = $derived(
    playground.hasStream ? (playground.streamDone ? playground.streamAssistantText : '') : (response?.output_text ?? '')
  );

  function resetDatasetSave() {
    saveEpoch++;
    initializedDatasetSelection = false;
    saveDatasetOpen = false;
    savingDataset = false;
    selectedDatasetId = '';
    newDatasetName = '';
    expectedOutputDraft = '';
    inputDraft = '';
    saveDatasetError = '';
  }

  $effect(() => {
    void playground.completedRequest;
    resetDatasetSave();
  });

  $effect(() => {
    if (!saveDatasetOpen) {
      initializedDatasetSelection = false;
      return;
    }
    const items = datasets;
    const isSuccess = datasetsQuery.isSuccess;
    if (!isSuccess) return;
    untrack(() => {
      if (selectedDatasetId && !items.some((ds) => ds.id === selectedDatasetId)) {
        selectedDatasetId = !newDatasetName ? (items[0]?.id ?? '') : '';
        initializedDatasetSelection = true;
        return;
      }
      if (!initializedDatasetSelection) {
        if (!selectedDatasetId && !newDatasetName && items.length > 0) {
          selectedDatasetId = items[0].id;
        }
        initializedDatasetSelection = true;
      }
    });
  });

  function openSaveToDataset() {
    const request = playground.completedRequest;
    if (saveDatasetOpen || !request) return resetDatasetSave();
    saveEpoch++;
    saveDatasetOpen = true;
    saveDatasetError = '';
    expectedOutputDraft = savableOutput;
    inputDraft =
      request.input ??
      request.messages?.findLast((message) => message.role === 'user')?.content ??
      (typeof request.request?.input === 'string' ? request.request.input : '');
  }

  async function saveToDataset() {
    const request = playground.completedRequest;
    if (savingDataset || !request) return;
    const epoch = saveEpoch;
    const context = playground.evaluationContext;
    const queryProjectId = datasetProjectId;
    const item = {
      input: inputDraft,
      variables: context?.variables ?? {},
      expected_output: expectedOutputDraft,
      metadata: { source: 'playground', route: request.model }
    };
    savingDataset = true;
    saveDatasetError = '';
    try {
      let targetDatasetId = selectedDatasetId;
      if (!targetDatasetId && newDatasetName.trim()) {
        if (!context?.projectId) {
          saveDatasetError = 'Run a project-scoped route or prompt before creating a new dataset.';
          return;
        }
        const created = await createEvalDataset(
          { project_id: context.projectId, name: newDatasetName.trim() },
          crypto.randomUUID()
        );
        recordCreatedEvalDataset(queryClient, created, queryProjectId);
        if (epoch !== saveEpoch || request !== playground.completedRequest || datasetProjectId !== queryProjectId)
          return;
        targetDatasetId = created.id;
        selectedDatasetId = created.id;
        newDatasetName = '';
      }
      if (!targetDatasetId) {
        saveDatasetError = 'Choose an existing dataset or enter a new dataset name.';
        return;
      }
      await createEvalDatasetItem(targetDatasetId, item, crypto.randomUUID());
      if (epoch !== saveEpoch) return;
      notify('Saved Playground case to evaluation dataset.');
      resetDatasetSave();
    } catch (cause) {
      if (epoch === saveEpoch) saveDatasetError = errorMessage(cause, 'Failed to save case to dataset.');
    } finally {
      if (epoch === saveEpoch) savingDataset = false;
    }
  }
</script>

{#snippet block(title: string, value: string, testId?: string)}
  <div class="output">
    <div class="output-head">
      <h3>{title}</h3>
      <CopyButton {value} context={title.toLowerCase()} class="button button-quiet button-sm" />
    </div>
    <CodeBlock label={title} maxHeight="28rem" data-testid={testId}>{value}</CodeBlock>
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

{#snippet toolTimeline(executions: PlaygroundToolExecution[])}
  {#if executions.length > 0}
    <div class="tool-timeline stack" data-testid="tool-execution-timeline">
      <div class="output-head">
        <h3>Tool executions ({executions.length})</h3>
      </div>
      {#if pendingApprovalTools.length > 0}
        <Callout tone="warning" title="Approval required for mutating tools" live="polite">
          <p>One or more tool calls can modify data or external state and were paused before live execution.</p>
          {#snippet actions()}
            <Button
              small
              variant="primary"
              busy={playground.running}
              disabled={playground.running}
              onclick={() => playground.approveToolsAndRerun?.(pendingApprovalTools)}
            >
              Approve {pendingApprovalTools.length === 1
                ? pendingApprovalTools[0]
                : `${pendingApprovalTools.length} tools`} &amp; re-run
            </Button>
          {/snippet}
        </Callout>
      {/if}
      <ol class="tool-exec-list">
        {#each executions as exec, index (`${exec.turn}-${exec.tool_call_id}-${index}`)}
          <li class="tool-exec-item" data-testid={`tool-execution-${index}`}>
            <div class="tool-exec-head">
              <div class="tool-exec-title">
                <span class="tool-exec-turn">Turn {exec.turn}</span>
                <strong class="mono">{exec.tool_name}</strong>
                {#if exec.source_name}
                  <StatusBadge tone="neutral" label={exec.source_name} />
                {/if}
                {#if exec.classification}
                  <StatusBadge
                    tone={exec.classification === 'read_only' ? 'success' : 'warning'}
                    label={exec.classification === 'read_only' ? 'Read-only' : stateTitle(exec.classification)}
                  />
                {/if}
              </div>
              <div class="tool-exec-meta">
                <StatusBadge tone={executionTone(exec.status)} label={executionStatusLabel(exec.status)} />
                {#if exec.executed || exec.latency_ms > 0}
                  <span class="mono tool-exec-latency">{formatInteger(exec.latency_ms)} ms</span>
                {/if}
              </div>
            </div>
            <details open={!exec.valid}>
              <summary>Arguments</summary>
              <CodeBlock label={`Arguments for ${exec.tool_name}`} maxHeight="16rem">
                {exec.arguments || '{}'}
              </CodeBlock>
            </details>
            {#if !exec.valid && exec.validation_errors?.length}
              <Callout tone="warning" title="Schema validation errors">
                <ul class="validation-errors">
                  {#each exec.validation_errors as errMsg, errIdx (`${errIdx}-${errMsg}`)}
                    <li>{errMsg}</li>
                  {/each}
                </ul>
              </Callout>
            {:else if exec.error_message && exec.status === 'approval_required'}
              <Callout tone="warning">
                <p>{exec.error_message}</p>
                {#snippet actions()}
                  <Button
                    small
                    variant="primary"
                    busy={playground.running}
                    disabled={playground.running}
                    onclick={() => playground.approveToolsAndRerun?.([exec.tool_name])}
                  >
                    Approve &amp; run {exec.tool_name}
                  </Button>
                {/snippet}
              </Callout>
            {:else if exec.error_message}
              <Callout tone={exec.status === 'grant_required' ? 'warning' : 'danger'}>
                <p>{exec.error_message}</p>
              </Callout>
            {/if}
            {#if exec.output}
              <details open>
                <summary>Tool output</summary>
                <CodeBlock label={`Output for ${exec.tool_name}`} maxHeight="20rem">{exec.output}</CodeBlock>
              </details>
            {/if}
          </li>
        {/each}
      </ol>
    </div>
  {/if}
{/snippet}

{#snippet toolCallResults()}
  {#if manualToolCalls.length}
    <div class="strict-group" data-testid="standard-tool-calls">
      <h3>Tool calls</h3>
      {#each manualToolCalls as call, index (call.id)}
        <div class="tool-call" data-testid={`standard-tool-call-${index}`}>
          <div class="output-head">
            <strong>Call {index + 1} · <span class="mono">{call.name}</span></strong>
            <span class="tool-call-id mono">{call.id}</span>
          </div>
          <details>
            <summary>Arguments</summary>
            <CodeBlock label="Tool call arguments" maxHeight="28rem">{call.arguments}</CodeBlock>
          </details>
          {#if playground.standardToolResults}
            <TextareaField
              label={`Mock result for call ${index + 1} (${call.name})`}
              bind:value={playground.standardToolResults[index]}
              rows={3}
              class="mono"
              spellcheck="false"
              placeholder={'{"result": "..."}'}
            />
          {/if}
        </div>
      {/each}
      {#if playground.continueToolCalls && playground.standardToolResults}
        <Button
          variant="primary"
          onclick={playground.continueToolCalls}
          busy={playground.running}
          disabled={playground.running ||
            manualToolCalls.some((_, index) => !(playground.standardToolResults[index] ?? '').trim())}
        >
          {playground.running ? 'Submitting tool results…' : 'Submit tool results'}
        </Button>
      {/if}
    </div>
  {/if}
{/snippet}

<section class="card result stack" aria-labelledby="result-title">
  <p class="sr-only" role="status" aria-atomic="true">{lifecycleStatus}</p>
  <div class="result-heading">
    <h2 id="result-title">Result</h2>
    <div class="result-heading-controls">
      {#if playground.hasStream}
        <label class="raw-toggle">
          <input type="checkbox" bind:checked={showRawFrames} />
          <span>Raw frames</span>
        </label>
      {/if}
      {#if savableOutput && playground.completedRequest && access.allows('POST /api/v1/evals/datasets/{dataset_id}/items')}
        <Button
          variant="quiet"
          disabled={savingDataset}
          onclick={openSaveToDataset}
          data-testid="save-to-dataset-btn"
          aria-expanded={saveDatasetOpen}
          aria-controls={saveDatasetOpen ? saveDatasetPanelId : undefined}
        >
          {saveDatasetOpen ? 'Close dataset save' : 'Save to dataset'}
        </Button>
      {/if}
      {#if !metrics && latencyMs !== null}
        <StatusBadge tone="success" label={`${formatInteger(latencyMs)} ms`} />
      {/if}
    </div>
  </div>

  {#if saveDatasetOpen}
    <div
      class="stack dataset-save-box"
      data-testid="save-to-dataset-panel"
      id={saveDatasetPanelId}
      use:handoffFocusOnUnmount={{ target: '[data-testid="save-to-dataset-btn"]' }}
    >
      <strong>Save run as evaluation test case</strong>
      {#if displayedDatasetError}
        <Callout tone="danger">{displayedDatasetError}</Callout>
      {/if}
      <SelectField
        label="Target dataset"
        placeholder="Create new dataset…"
        options={datasets.map((ds) => ({ value: ds.id, label: `${ds.name} (${ds.item_count} items)` }))}
        bind:value={selectedDatasetId}
      />
      {#if !selectedDatasetId}
        <InputField label="New dataset name" bind:value={newDatasetName} />
      {/if}
      <TextareaField label="Test case input" rows={3} bind:value={inputDraft} />
      <TextareaField label="Expected output" rows={3} bind:value={expectedOutputDraft} />
      <div class="page-actions">
        <Button variant="primary" busy={savingDataset} disabled={savingDataset} onclick={() => void saveToDataset()}>
          Save test case
        </Button>
        <Button variant="quiet" disabled={savingDataset} onclick={resetDatasetSave}>Cancel</Button>
      </div>
    </div>
  {/if}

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
    {@render toolTimeline(toolExecutions)}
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
        <p class="inline-status">Streaming response…</p>
      {:else}
        <div aria-hidden="true">
          <Skeleton label="Streaming response…" />
        </div>
      {/if}
    {/if}
    {@render toolCallResults()}
    {#if playground.streamDone}
      {@const done = playground.streamDone}
      {@render facts([
        { term: 'Response ID', value: done.id ?? 'Not reported', code: true },
        { term: 'Route', value: done.model ?? 'Not reported' },
        { term: 'Provider model', value: done.provider_model ?? 'Not reported' },
        { term: 'Finish reason', value: done.finish_reason ? stateTitle(done.finish_reason) : 'Not reported' },
        usageFacts('Input tokens', done.usage?.input_tokens),
        usageFacts('Output tokens', done.usage?.output_tokens)
      ])}
    {/if}
  {:else if playground.mutation.isPending}
    <Skeleton label="Waiting for the route…" />
  {:else if playground.mutation.isError && !abortError(playground.mutation.error)}
    <Callout tone="danger">
      {errorMessage(playground.mutation.error, 'The playground request failed.')}
    </Callout>
  {:else if response}
    {#if response.refusal}
      <Callout tone="warning" title="The model refused this request" live="assertive">
        <p>{response.refusal}</p>
      </Callout>
    {/if}
    {#if !hasResultContent}
      <EmptyState title="No content returned">
        The route completed successfully without returning text, tool calls, or structured output.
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
    {@render toolTimeline(toolExecutions)}
    {@render toolCallResults()}
    {#if response.structured_output !== undefined && response.structured_output !== null}
      {@render block('Structured output', JSON.stringify(response.structured_output, null, 2))}
    {/if}
    {@render facts([
      { term: 'Response ID', value: response.id, code: true },
      { term: 'Route', value: response.model },
      { term: 'Provider model', value: response.provider_model ?? 'Not reported' },
      { term: 'Finish reason', value: response.finish_reason ? stateTitle(response.finish_reason) : 'Not reported' },
      usageFacts('Input tokens', response.usage?.input_tokens),
      usageFacts('Cached input tokens', response.usage?.cached_input_tokens),
      usageFacts('Output tokens', response.usage?.output_tokens),
      usageFacts('Reasoning tokens', response.usage?.reasoning_tokens)
    ])}
  {:else if playground.publicMode === 'native'}
    {#if playground.publicBusy === 'native'}
      <Skeleton label="Running public native operation…" />
    {:else if playground.publicError}
      <Callout tone="danger">{playground.publicError}</Callout>
    {:else if playground.nativeResult}
      <OperationResult
        operation={playground.nativeResult.operation}
        response={playground.nativeResult.result.response}
        responseRaw={playground.nativeResult.result.raw}
        request={playground.nativeResult.result.request}
      />
      {@render facts([
        { term: 'Route', value: playground.nativeResult.route, code: true },
        { term: 'Operation', value: stateLabel(playground.nativeResult.operation) },
        { term: 'Dialect', value: playground.nativeResult.dialect, code: true }
      ])}
    {/if}
  {:else if playground.publicMode === 'audio'}
    {#if playground.publicBusy === 'audio'}
      <Skeleton label="Translating audio…" />
    {:else if playground.publicError}
      <Callout tone="danger">{playground.publicError}</Callout>
    {:else if playground.audioResult}
      {@render block('Translation', playground.audioResult.text, 'audio-translation-result')}
      {@render facts([
        { term: 'Route', value: playground.audioResult.route, code: true },
        { term: 'Response format', value: playground.audioResult.format, code: true }
      ])}
    {/if}
  {:else if playground.publicMode === 'strict'}
    {#if playground.publicError}
      <Callout tone="danger">{playground.publicError}</Callout>
    {/if}
    {#if playground.strictPending && !playground.publicBusy}
      <Callout tone="warning" live="polite">
        The request may have reached the provider. Recover the same submission to check for a committed delivery.
        Starting a new one would be new inference.
        {#snippet actions()}
          <Button small onclick={playground.recoverStrict} disabled={!playground.publicApiKey.trim()}>
            Recover committed delivery
          </Button>
        {/snippet}
      </Callout>
    {/if}
    {#if playground.publicBusy === 'strict-first' || (playground.publicBusy === 'strict-recover' && !playground.strictActiveTurn)}
      <Skeleton label="Waiting for ready continuation…" />
    {/if}
    {#if playground.strictTurns.length > 1}
      <div class="branches" role="group" aria-label="Ready continuation branches">
        {#each playground.strictTurns as turn, index (turn.submission)}
          <Button
            small
            aria-pressed={playground.strictActiveIndex === index}
            onclick={() => playground.selectStrictTurn(index)}
          >
            Turn {index + 1}{turn.assistant.tool_calls?.length ? ' · tools' : ' · final'}
          </Button>
        {/each}
      </div>
    {/if}
    {#if playground.strictActiveTurn}
      {@const active = playground.strictActiveTurn}
      {@const calls = playground.strictToolCalls}
      <Callout tone="success" title="Recoverable continuation ready">
        Tool actions became available after the encrypted state commit.
      </Callout>
      {#if active.observations.length}
        <div class="strict-group">
          <h3>Ordered client observations</h3>
          <ol class="observations">
            {#each active.observations as observation, index (index)}
              <li>
                <strong>{stateTitle(observation.type)} · {observation.phase}</strong>
                {#if observation.type === 'thinking' || observation.type === 'redacted_thinking'}
                  <span>Opaque reasoning dependency retained, content hidden.</span>
                {:else if observation.type === 'text' && observation.text}
                  <span>{observation.text}</span>
                {:else if observation.type === 'tool_use' && observation.name}
                  <span class="mono">{observation.name}</span>
                {/if}
              </li>
            {/each}
          </ol>
        </div>
      {/if}
      {#if active.assistant.content || !calls.length}
        {@render block('Assistant text', active.assistant.content || 'No ordinary text')}
      {/if}
      {#if active.nativeUsageRaw}
        <details>
          <summary>Native provider usage categories</summary>
          <CodeBlock label="Native usage" maxHeight="28rem">{active.nativeUsageRaw}</CodeBlock>
        </details>
      {/if}
      {#if calls.length}
        <div class="strict-group">
          <h3>Ready tool calls</h3>
          {#each calls as call, index (call.id)}
            <div class="tool-call">
              <div class="output-head">
                <strong>Call {index + 1} · <span class="mono">{call.function.name}</span></strong>
              </div>
              <details>
                <summary>Arguments</summary>
                <CodeBlock label="Tool call arguments" maxHeight="28rem">{call.function.arguments}</CodeBlock>
              </details>
              <TextareaField
                label={`Result for call ${index + 1}`}
                bind:value={playground.strictToolResults[index]}
                rows={3}
                class="mono"
                spellcheck="false"
              />
            </div>
          {/each}
          <Button
            variant="primary"
            onclick={playground.continueStrict}
            busy={playground.publicBusy === 'strict-next'}
            disabled={playground.running ||
              !playground.publicApiKey.trim() ||
              playground.strictToolResults.some((value) => !value?.trim())}
          >
            {playground.publicBusy === 'strict-next' ? 'Submitting tool results…' : 'Submit ordered tool results'}
          </Button>
        </div>
      {/if}
      {@render facts([
        { term: 'Submission ID', value: active.submission, code: true },
        { term: 'Route', value: playground.strictRoute, code: true },
        { term: 'Finish reason', value: stateTitle(active.finish) }
      ])}
    {/if}
  {:else}
    <EmptyState title="Ready to test">
      Select a route and send a request on the left to inspect its response, latency, and token usage.
    </EmptyState>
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
  .branches {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
  }
  .branches :global(.button[aria-pressed='true']) {
    border-color: var(--foreground);
    background: var(--surface-selected);
  }
  .strict-group {
    display: grid;
    min-width: 0;
    gap: 0.5rem;
  }
  .observations {
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    padding: 0;
    margin: 0;
    list-style: none;
  }
  .observations li {
    padding: 0.5rem 0.75rem;
  }
  .observations li + li {
    border-top: 1px solid var(--border-hairline);
  }
  .observations li span {
    display: block;
    color: var(--foreground-muted);
    white-space: pre-wrap;
    font-size: var(--text-control-sm);
  }
  .tool-call {
    display: grid;
    gap: 0.5rem;
    padding-top: 0.75rem;
    border-top: 1px solid var(--border-hairline);
  }
  .tool-call-id {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .tool-timeline {
    min-width: 0;
  }
  .tool-exec-list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.75rem;
  }
  .tool-exec-item {
    display: grid;
    gap: 0.5rem;
    padding: 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
    min-width: 0;
  }
  .tool-exec-head {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }
  .tool-exec-title,
  .tool-exec-meta {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.4rem;
    min-width: 0;
  }
  .tool-exec-turn,
  .tool-exec-latency {
    font-size: var(--text-caption);
    color: var(--foreground-muted);
  }
  .validation-errors {
    margin: 0;
    padding-left: 1.25rem;
    font-size: var(--text-control-sm);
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
