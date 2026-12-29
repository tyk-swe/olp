<script lang="ts">
  import { resolve } from '$app/paths';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import ConfirmDialog from '#lib/components/ConfirmDialog.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import FilterStatus from '#lib/components/FilterStatus.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import StatusAnnouncer from '#lib/components/StatusAnnouncer.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { parseJsonObject, validateJsonText } from '#lib/editing/json.js';
  import { guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
  import {
    testServerTool,
    type MCPCertifiedTool,
    type MCPServer,
    type MCPServerToolTestResponse
  } from './serverApi.js';
  import { extractSchemaProperties, sampleArgumentsForSchema } from './toolSchema.js';

  let { current, canTest = false }: { current: MCPServer; canTest?: boolean } = $props();

  let search = $state('');
  let selectedToolName = $state('');
  let argsText = $state('{}');
  let activeMode = $state<'validate' | 'live'>('validate');
  let confirmingLive = $state(false);
  let lastResult = $state<MCPServerToolTestResponse | null>(null);
  let resultRevision = $state(0);

  const testAction = useAction();

  export function isBusy() {
    return testAction.busy;
  }

  guardUnsavedChanges(() => testAction.busy, {
    includeSearch: true,
    title: 'Leave while tool test is running?',
    body: 'A tool test request is still in progress. Leave this tab anyway?',
    confirmLabel: 'Leave anyway'
  });

  const tools = $derived(current.catalog?.tools ?? []);
  const filteredTools = $derived.by(() => {
    const query = search.trim().toLowerCase();
    if (!query) return tools;
    return tools.filter(
      (tool) => tool.name.toLowerCase().includes(query) || tool.description.toLowerCase().includes(query)
    );
  });

  const selectedTool = $derived<MCPCertifiedTool | null>(tools.find((tool) => tool.name === selectedToolName) ?? null);
  const selectedProperties = $derived(selectedTool ? extractSchemaProperties(selectedTool.input_schema) : []);
  const sampleJson = $derived(
    selectedTool ? JSON.stringify(sampleArgumentsForSchema(selectedTool.input_schema), null, 2) : '{}'
  );

  const argsValidation = $derived(
    validateJsonText(argsText, {
      rootType: 'object',
      allowEmpty: false,
      requiredMessage: 'Enter a JSON object of tool arguments.',
      rootTypeMessage: 'Tool arguments must be a JSON object.'
    })
  );

  const requiresUserGrant = $derived(Boolean(current.oauth || current.delegation));
  const isRetired = $derived(Boolean(current.retired_at));
  const isDisabled = $derived(!current.enabled && !isRetired);
  const canRunAnyTest = $derived(canTest && !isRetired && !isDisabled);
  const canRunLiveTest = $derived(canRunAnyTest && !requiresUserGrant);
  const rawCatalogJson = $derived(JSON.stringify(current.catalog, null, 2));

  function selectTool(tool: MCPCertifiedTool) {
    selectedToolName = tool.name;
    argsText = JSON.stringify(sampleArgumentsForSchema(tool.input_schema), null, 2);
    lastResult = null;
    confirmingLive = false;
    testAction.reset();
  }

  function resetSample() {
    argsText = sampleJson;
    lastResult = null;
    testAction.reset();
  }

  function runTest(mode: 'validate' | 'live') {
    if (!selectedTool || !argsValidation.ok) return;
    const parsedArgs = parseJsonObject(argsText);
    if (!parsedArgs) return;
    activeMode = mode;
    return testAction.run(
      () => testServerTool(current.id, { tool_name: selectedTool.name, arguments: parsedArgs, mode }),
      (response) => {
        lastResult = response;
        resultRevision += 1;
      }
    );
  }

  const resultAnnouncement = $derived.by(() => {
    if (!lastResult || lastResult.error_message) return '';
    if (lastResult.validation_errors.length > 0) {
      const count = lastResult.validation_errors.length;
      return `Schema validation failed with ${count} ${count === 1 ? 'error' : 'errors'}.`;
    }
    switch (lastResult.status) {
      case 'valid':
        return `Arguments valid for ${lastResult.tool_name}.`;
      case 'succeeded':
        return `Live test succeeded for ${lastResult.tool_name} in ${lastResult.latency_ms} ms.`;
      case 'tool_error':
        return `Tool ${lastResult.tool_name} returned an error in ${lastResult.latency_ms} ms.`;
      default:
        return `${statusLabel(lastResult.status)} for ${lastResult.tool_name}.`;
    }
  });

  function statusTone(status: MCPServerToolTestResponse['status']): 'success' | 'warning' | 'danger' | 'neutral' {
    switch (status) {
      case 'valid':
      case 'succeeded':
        return 'success';
      case 'invalid_arguments':
      case 'tool_error':
        return 'warning';
      case 'upstream_error':
        return 'danger';
      default:
        return 'neutral';
    }
  }

  function statusLabel(status: MCPServerToolTestResponse['status']): string {
    switch (status) {
      case 'valid':
        return 'Arguments valid';
      case 'invalid_arguments':
        return 'Schema mismatch';
      case 'succeeded':
        return 'Succeeded';
      case 'tool_error':
        return 'Tool returned error';
      case 'upstream_error':
        return 'Upstream error';
      default:
        return status;
    }
  }
</script>

<div class="tool-tester">
  {#if tools.length === 0}
    <section class="stack-card">
      <div class="section-header">
        <h3>Certified tools</h3>
        <StatusBadge label="0 tools" />
      </div>
      <p class="muted">
        No certified tools in this catalog yet. Preview and approve the live catalog to adopt tools for this server.
      </p>
      <details class="raw-catalog">
        <summary>Raw certified catalog JSON</summary>
        <div class="raw-catalog-actions">
          <CopyButton value={rawCatalogJson} label="Copy catalog JSON" context={current.name} />
        </div>
        <CodeBlock label="Certified tool catalog">{rawCatalogJson}</CodeBlock>
      </details>
    </section>
  {:else}
    <div class="tester-layout">
      <section class="stack-card tool-sidebar">
        <div class="section-header">
          <h3>Certified tools</h3>
          <StatusBadge label={`${tools.length} ${tools.length === 1 ? 'tool' : 'tools'}`} />
        </div>
        <InputField
          label="Search certified tools"
          type="search"
          placeholder="Filter by tool name or description"
          bind:value={search}
        />
        <FilterStatus
          count={filteredTools.length}
          filtering={search.trim().length > 0}
          itemLabel={['certified tool', 'certified tools']}
          filterKey={search.trim().toLowerCase()}
        />

        {#if filteredTools.length === 0}
          <p class="muted">No certified tools match “{search.trim()}”.</p>
        {:else}
          <ul class="tool-list">
            {#each filteredTools as tool (tool.name)}
              {@const props = extractSchemaProperties(tool.input_schema)}
              {@const requiredCount = props.filter((prop) => prop.required).length}
              {@const active = selectedToolName === tool.name}
              <li class="tool-item" class:selected={active}>
                <div class="tool-item-main">
                  <div class="tool-item-title">
                    <code>{tool.name}</code>
                    {#if requiredCount > 0}
                      <StatusBadge label={`${requiredCount} required`} />
                    {/if}
                  </div>
                  {#if tool.description}
                    <p class="tool-description">{tool.description}</p>
                  {/if}
                </div>
                <Button
                  small
                  variant={active ? 'primary' : 'secondary'}
                  srContext={tool.name}
                  aria-pressed={active}
                  onclick={() => selectTool(tool)}
                >
                  {active ? 'Selected' : 'Inspect'}
                </Button>
              </li>
            {/each}
          </ul>
        {/if}

        <details class="raw-catalog">
          <summary>Raw certified catalog JSON</summary>
          <div class="raw-catalog-actions">
            <CopyButton value={rawCatalogJson} label="Copy catalog JSON" context={current.name} />
          </div>
          <CodeBlock label="Certified tool catalog">{rawCatalogJson}</CodeBlock>
        </details>
      </section>

      <div class="tool-workspace">
        {#if selectedTool}
          <section class="stack-card tool-detail">
            <div class="detail-header">
              <h4><code>{selectedTool.name}</code></h4>
              {#if canRunLiveTest}
                <StatusBadge tone="warning" label="Live test contacts remote server" />
              {/if}
            </div>
            {#if selectedTool.description}
              <p class="tool-description">{selectedTool.description}</p>
            {/if}

            <div class="schema-summary">
              <h5>Input schema</h5>
              {#if selectedProperties.length > 0}
                <ul class="param-list">
                  {#each selectedProperties as prop (prop.name)}
                    <li class="param-item">
                      <div class="param-head">
                        <code>{prop.name}</code>
                        <span class="param-type">{prop.type}</span>
                        {#if prop.required}
                          <StatusBadge tone="accent" label="Required" />
                        {/if}
                      </div>
                      {#if prop.description}
                        <p class="param-description">{prop.description}</p>
                      {/if}
                    </li>
                  {/each}
                </ul>
              {:else}
                <p class="muted">This tool takes no structured input parameters.</p>
              {/if}
              <details class="schema-raw">
                <summary>Input schema JSON</summary>
                <CodeBlock label={`Input schema for ${selectedTool.name}`}>
                  {JSON.stringify(selectedTool.input_schema, null, 2)}
                </CodeBlock>
              </details>
            </div>

            {#if isRetired}
              <Callout tone="info" title="Server retired">
                Retired servers are read-only and cannot execute tool tests.
              </Callout>
            {:else if isDisabled}
              <Callout tone="warning" title="Server disabled">
                Enable this MCP server before validating or running tool tests.
              </Callout>
            {:else if !canTest}
              <Callout tone="info" title="Read-only access">
                You can browse certified tools and schemas here. Configuration permission is required to run tool tests.
              </Callout>
            {:else}
              {#if requiresUserGrant}
                <Callout tone="warning" title="Personal user grant required">
                  This server uses {current.delegation ? 'delegation' : 'personal OAuth grants'} rather than a static server
                  credential. Live tool tests cannot run with a static credential; enroll a personal grant to invoke tools.
                  {#snippet actions()}
                    <a class="button button-secondary button-sm" href={resolve('agents/grants')}>
                      Manage personal grants
                    </a>
                  {/snippet}
                </Callout>
              {/if}

              <div class="tester-form">
                <JsonField
                  label="Tool arguments (JSON)"
                  bind:value={argsText}
                  rootType="object"
                  allowEmpty={false}
                  rows={6}
                  hint="Pre-filled with valid JSON matching required schema keys. Validate arguments before contacting the remote server."
                />

                <div class="page-actions">
                  <Button
                    variant="secondary"
                    busy={testAction.busy && activeMode === 'validate'}
                    disabled={testAction.busy || !argsValidation.ok}
                    onclick={() => runTest('validate')}
                  >
                    Validate arguments
                  </Button>
                  {#if canRunLiveTest}
                    <Button
                      variant="primary"
                      busy={testAction.busy && activeMode === 'live'}
                      disabled={testAction.busy || !argsValidation.ok}
                      onclick={() => (confirmingLive = true)}
                    >
                      Run live test
                    </Button>
                  {/if}
                  <Button small variant="quiet" busy={false} disabled={testAction.busy} onclick={resetSample}>
                    Reset sample
                  </Button>
                </div>

                {#if testAction.error}
                  <Callout tone="danger" title="Test request failed">
                    {testAction.error}
                  </Callout>
                {/if}

                <StatusAnnouncer message={resultAnnouncement} revision={resultRevision} />
              </div>
            {/if}
          </section>

          {#if lastResult}
            <section class="stack-card test-output">
              <div class="output-header">
                <StatusBadge tone={statusTone(lastResult.status)} label={statusLabel(lastResult.status)} />
                <StatusBadge label={lastResult.mode === 'live' ? 'Live call' : 'Dry-run'} />
                {#if lastResult.executed}
                  <StatusBadge label={`${lastResult.latency_ms} ms`} />
                {/if}
              </div>

              {#if lastResult.validation_errors.length > 0}
                <Callout tone="warning" title="Schema validation errors">
                  <ul class="error-list">
                    {#each lastResult.validation_errors as issue, index (index)}
                      <li>{issue}</li>
                    {/each}
                  </ul>
                </Callout>
              {/if}

              {#if lastResult.error_message}
                <Callout tone="danger" title={lastResult.error_code ?? 'Execution error'}>
                  {lastResult.error_message}
                </Callout>
              {/if}

              {#if lastResult.executed && !lastResult.error_message}
                {#if lastResult.content.length > 0}
                  <div class="content-blocks">
                    <h5>Tool output</h5>
                    {#each lastResult.content as block, index (index)}
                      <div class="content-block">
                        <div class="content-block-meta">
                          <StatusBadge label={block.type} />
                          {#if block.mimeType}
                            <span class="muted">{block.mimeType}</span>
                          {/if}
                        </div>
                        {#if block.type === 'text' && block.text !== undefined}
                          <CodeBlock label={`Tool output text block ${index + 1}`}>{block.text}</CodeBlock>
                        {:else if block.type === 'resource' && block.resource}
                          <p class="muted">Resource URI: <code>{block.resource.uri}</code></p>
                          {#if block.resource.text}
                            <CodeBlock label={`Resource text ${index + 1}`}>{block.resource.text}</CodeBlock>
                          {:else if block.resource.blob}
                            <p class="muted">Binary resource payload ({block.resource.blob.length} base64 chars)</p>
                          {/if}
                        {:else if block.type === 'resource_link'}
                          <p class="muted">
                            Link: <code>{block.uri}</code>
                            {#if block.name}
                              ({block.name}){/if}
                          </p>
                        {:else}
                          <CodeBlock label={`Tool output block ${index + 1}`}>
                            {JSON.stringify(block, null, 2)}
                          </CodeBlock>
                        {/if}
                      </div>
                    {/each}
                  </div>
                {:else if !lastResult.structured_content}
                  <p class="muted">Tool returned an empty content list.</p>
                {/if}

                {#if lastResult.structured_content}
                  <div class="content-blocks">
                    <h5>Structured content</h5>
                    <CodeBlock label="Structured tool output">
                      {JSON.stringify(lastResult.structured_content, null, 2)}
                    </CodeBlock>
                  </div>
                {/if}
              {/if}
            </section>
          {/if}
        {:else}
          <section class="stack-card">
            <EmptyState title="Select a certified tool">
              Choose a tool from the list to inspect its input schema, validate JSON arguments, or run a live test.
            </EmptyState>
          </section>
        {/if}
      </div>
    </div>
  {/if}
</div>

{#if confirmingLive && selectedTool}
  <ConfirmDialog
    title={`Run live test for ${selectedTool.name}?`}
    body={`This sends a live MCP tools/call request to ${current.endpoint || current.name} using the server's saved credential and may trigger remote side effects.`}
    confirmLabel="Confirm live test"
    disabled={testAction.busy}
    onSettle={(confirmed) => {
      if (confirmed) void runTest('live');
    }}
    onClose={() => {
      confirmingLive = false;
    }}
  />
{/if}

<style>
  .tool-tester {
    display: grid;
    gap: var(--space);
  }

  .tester-layout {
    display: grid;
    grid-template-columns: minmax(18rem, 38%) minmax(0, 62%);
    align-items: start;
    gap: var(--space);
  }

  .tool-sidebar,
  .tool-workspace {
    min-width: 0;
    display: grid;
    gap: var(--space);
  }

  @media (max-width: 60rem) {
    .tester-layout {
      grid-template-columns: minmax(0, 1fr);
    }
  }

  .section-header,
  .detail-header,
  .output-header,
  .tool-item-title,
  .param-head,
  .content-block-meta {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-tight);
  }

  .section-header,
  .detail-header {
    justify-content: space-between;
  }

  .section-header h3,
  .detail-header h4,
  .schema-summary h5,
  .content-blocks h5 {
    margin: 0;
  }

  .tool-list,
  .param-list,
  .error-list {
    margin: 0;
    padding: 0;
    list-style: none;
    display: grid;
    gap: var(--space-tight);
  }

  .error-list {
    list-style: disc;
    padding-left: 1.25rem;
  }

  .tool-item {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: var(--space-tight);
    padding: 0.625rem 0.75rem;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-card);
    background: var(--surface);
  }

  .tool-item.selected {
    border-color: var(--border-selected);
    background: var(--surface-subtle);
  }

  .tool-item-main {
    min-width: 0;
    display: grid;
    gap: 0.25rem;
  }

  .tool-description,
  .param-description {
    margin: 0;
    font-size: var(--text-body-sm);
    color: var(--foreground-muted);
    overflow-wrap: anywhere;
  }

  .tool-detail {
    display: grid;
    gap: var(--space);
  }

  .schema-summary,
  .tester-form,
  .test-output,
  .content-blocks,
  .content-block {
    display: grid;
    gap: var(--space-tight);
  }

  .param-item {
    padding: 0.5rem 0.625rem;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-item);
    background: var(--surface-subtle);
    display: grid;
    gap: 0.25rem;
  }

  .param-type {
    font-family: var(--font-mono);
    font-size: var(--text-caption);
    color: var(--foreground-subtle);
  }

  .raw-catalog {
    padding-top: var(--space-tight);
    border-top: 1px solid var(--border-hairline);
  }

  .raw-catalog-actions {
    display: flex;
    justify-content: flex-end;
    margin: var(--space-tight) 0;
  }
</style>
