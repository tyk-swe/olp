<script lang="ts">
  import { onMount } from 'svelte';
  import { resolve } from '$app/paths';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { MCP_CLIENT_TARGETS, mcpClientSnippet, mcpGatewayUrl, type MCPClientTarget } from './mcpSnippets.js';

  export type MCPToolsetOption = { readonly id: string; readonly name: string };

  let {
    heading = 'Connect MCP clients',
    headingLevel = 'h3',
    endpoint = '',
    toolsetId,
    toolsets,
    serverName,
    secret,
    defaultClient = 'cursor',
    showApiKeysLink = false
  }: {
    heading?: string;
    headingLevel?: 'h2' | 'h3';
    endpoint?: string;
    toolsetId?: string;
    toolsets?: readonly MCPToolsetOption[];
    serverName?: string;
    secret?: string;
    defaultClient?: MCPClientTarget;
    showApiKeysLink?: boolean;
  } = $props();

  const groupId = $props.id();
  let detectedOrigin = $state(typeof window !== 'undefined' ? window.location.origin : '');
  let chosenClient = $state<MCPClientTarget | undefined>(undefined);
  let chosenScope = $state<string | undefined>(undefined);

  const selectedClient = $derived(chosenClient ?? defaultClient);
  const activeClient = $derived(
    MCP_CLIENT_TARGETS.find((item) => item.value === selectedClient) ?? MCP_CLIENT_TARGETS[0]
  );

  const scopeOptions = $derived.by(() => {
    if (!toolsets || toolsets.length === 0) return [];
    return [
      ...toolsets.map((item) => ({ value: item.id, label: `Toolset: ${item.name} (/mcp?toolset_id=${item.id})` })),
      { value: '', label: 'Federated endpoint (/mcp)' }
    ];
  });

  const activeToolsetId = $derived.by(() => {
    if (toolsetId !== undefined) return toolsetId;
    if (!toolsets || toolsets.length === 0) return '';
    if (chosenScope !== undefined && (chosenScope === '' || toolsets.some((item) => item.id === chosenScope))) {
      return chosenScope;
    }
    return toolsets[0].id;
  });

  const resolvedOrigin = $derived(endpoint || detectedOrigin);
  const gatewayUrl = $derived(mcpGatewayUrl(resolvedOrigin, activeToolsetId || undefined));
  const snippet = $derived(
    mcpClientSnippet({
      client: activeClient.value,
      endpoint: resolvedOrigin,
      toolsetId: activeToolsetId || undefined,
      secret,
      serverName
    })
  );

  onMount(() => {
    detectedOrigin = window.location.origin;
  });

  function selectClient(value: string) {
    const match = MCP_CLIENT_TARGETS.find((item) => item.value === value);
    if (match) chosenClient = match.value;
  }
</script>

<div class="mcp-connect">
  {#if heading}
    <div class="mcp-connect-header">
      {#if headingLevel === 'h2'}
        <h2>{heading}</h2>
      {:else}
        <h3>{heading}</h3>
      {/if}
      <p class="section-help">
        Use a project API key with the <code>tools</code> scope in the <code>Authorization: Bearer</code> header.
      </p>
    </div>
  {:else}
    <p class="section-help">
      Use a project API key with the <code>tools</code> scope in the <code>Authorization: Bearer</code> header.
    </p>
  {/if}

  <p class="section-help">
    Running a tool needs a client that sends an <code>olp.call_id</code> retry key in <code>params._meta</code> on each
    <code>tools/call</code>. Standard MCP clients do not add it on their own. See “Discovering, simulating, and calling
    MCP tools” in <code>docs/use/agents.md</code>.
  </p>

  {#if scopeOptions.length > 0}
    <div class="scope-picker">
      <SelectField
        label="Endpoint scope"
        value={activeToolsetId}
        options={scopeOptions}
        onchange={(event) => {
          chosenScope = event.currentTarget.value;
        }}
      />
    </div>
  {/if}

  <div class="gateway-url-row">
    <span class="gateway-url-label">Gateway URL</span>
    <code>{gatewayUrl}</code>
    <CopyButton value={gatewayUrl} context="MCP gateway URL" class="button button-sm button-quiet" />
  </div>

  <SegmentedRadioGroup
    label="Client"
    name={`mcp-client-${groupId}`}
    value={activeClient.value}
    items={MCP_CLIENT_TARGETS}
    onChange={selectClient}
  />

  <div class="snippet-section">
    <span class="snippet-label">{activeClient.label} configuration</span>
    <CodeBlock label={`${activeClient.label} configuration`} code={snippet} />
  </div>

  <div class="connect-actions">
    <CopyButton
      value={snippet}
      label="Copy snippet"
      copiedLabel="Snippet copied"
      context="MCP client configuration"
      class="button button-primary button-sm"
    />
    {#if showApiKeysLink}
      <a class="button button-quiet button-sm" href={resolve('keys')}>Manage API keys</a>
    {/if}
  </div>
</div>

<style>
  .mcp-connect {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: 0.75rem;
  }

  .mcp-connect-header {
    display: grid;
    gap: 0.25rem;
  }

  h2,
  h3 {
    margin: 0;
  }

  h3 {
    font-size: var(--text-body);
    font-weight: 600;
  }

  p {
    margin: 0;
  }

  .scope-picker {
    max-width: 28rem;
  }

  .gateway-url-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-tight);
    padding: 0.5rem 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-item);
    background: var(--surface-subtle);
  }

  .gateway-url-label {
    color: var(--foreground-muted);
    font-size: var(--text-control-sm);
    font-weight: 500;
  }

  .gateway-url-row code {
    min-width: 0;
    flex: 1 1 12rem;
    font-size: var(--text-control-sm);
    overflow-wrap: anywhere;
  }

  .snippet-section {
    display: grid;
    gap: 0.375rem;
  }

  .snippet-label {
    font-size: var(--text-control-sm);
    font-weight: 500;
  }

  .connect-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-tight);
  }
</style>
