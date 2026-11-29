<script lang="ts">
  import { resolve } from '$app/paths';
  import Callout from '#lib/components/Callout.svelte';
  import type { PublicationForm, ServerPricingForm } from './form.js';
  import { listServers, type MCPServer, type ToolPin } from './api.js';

  let {
    form = $bindable(),
    server = $bindable(),
    serverID = $bindable(),
    pricing = $bindable(),
    servers,
    busy,
    canPrice,
    pricingNotice,
    onChooseServer,
    onSavePricing,
    onAddTool
  }: {
    form: PublicationForm;
    server: MCPServer | null;
    serverID: string;
    pricing: ServerPricingForm | null;
    servers: Awaited<ReturnType<typeof listServers>>;
    busy: boolean;
    canPrice: boolean;
    pricingNotice: string;
    onChooseServer: () => void;
    onSavePricing: () => void;
    onAddTool: (name: string) => void;
  } = $props();

  const classificationLabels: Record<
    NonNullable<ToolPin['classification']>,
    string
  > = {
    read_only: 'Read-only',
    approval_required: 'Approval required'
  };

  function classifyTool(alias: string, value: string) {
    const classification =
      value === 'read_only' || value === 'approval_required'
        ? value
        : undefined;
    form.tools = form.tools.map((tool) =>
      tool.alias === alias ? { ...tool, classification } : tool
    );
  }
</script>

<a class="text-button" href={resolve('mcp-servers')}>
  Register or manage MCP servers
</a>

<label class="form-field">
  Certified MCP server
  <select
    aria-label="Certified MCP server"
    bind:value={serverID}
    onchange={onChooseServer}
  >
    <option value="">Choose a server</option>
    {#each servers.filter((value) => value.project_id === form.project && value.enabled) as value (value.id)}
      <option value={value.id}>{value.name}</option>
    {/each}
  </select>
</label>
{#if server}
  <p class="section-help">
    Transport <code>{server.transport}</code>, MCP
    <code>{server.catalog.protocol_version}</code>, catalog
    <code>{server.catalog.digest}</code>
  </p>
  <div class="page-actions">
    {#each server.catalog.tools as tool (tool.name)}
      <button
        class="button button-secondary button-sm"
        type="button"
        onclick={() => onAddTool(tool.name)}
        disabled={form.tools.length >= 128 ||
          form.tools.some(
            (value) =>
              value.server_id === server?.id && value.name === tool.name
          )}
      >
        Add {tool.name}
      </button>
    {/each}
  </div>
{/if}
{#if form.tools.length}
  <ul>
    {#each form.tools as tool (tool.alias)}
      <li>
        <span>{tool.name} <code>{tool.revision_id}</code></span>
        <label class="form-field">
          Execution classification
          <select
            aria-label={`Execution classification for ${tool.name}`}
            value={tool.classification ?? ''}
            onchange={(event) =>
              classifyTool(tool.alias, event.currentTarget.value)}
          >
            <option value="">Unclassified</option>
            {#each Object.entries(classificationLabels) as [value, label] (value)}
              <option {value}>{label}</option>
            {/each}
          </select>
        </label>
        <button
          class="button button-quiet button-sm"
          type="button"
          onclick={() =>
            (form.tools = form.tools.filter(
              (value) => value.alias !== tool.alias
            ))}
        >
          Remove
        </button>
      </li>
    {/each}
  </ul>
{/if}
<p class="section-help">
  Each tool is pinned to its certified server revision, and a catalog change
  revokes its live access. Only tools marked read-only can run automatically in
  a gateway workflow.
</p>
{#if server && pricing}
  <fieldset>
    <legend>Tool pricing and limits</legend>
    <div class="form-grid">
      <label class="form-field">
        Server unit price (blank unpriced, 0 free)
        <input bind:value={pricing.unitPrice} inputmode="decimal" />
      </label>
      {#each server.catalog.tools as tool (tool.name)}
        <label class="form-field">
          {tool.name} unit price
          <input
            bind:value={pricing.toolPrices[tool.name]}
            inputmode="decimal"
          />
        </label>
      {/each}
      <label class="form-field">
        Server calls per minute
        <input bind:value={pricing.callsPerMinute} inputmode="numeric" />
      </label>
      <label class="form-field">
        Server max concurrency
        <input bind:value={pricing.maxConcurrency} inputmode="numeric" />
      </label>
      <label class="form-field">
        Per-key calls per minute
        <input bind:value={pricing.perKeyCallsPerMinute} inputmode="numeric" />
      </label>
      <label class="form-field">
        Per-key max concurrency
        <input bind:value={pricing.perKeyMaxConcurrency} inputmode="numeric" />
      </label>
    </div>
    <p class="section-help">
      Prices use the installation pricing currency and are pinned to the
      certified server revision. Saving recertifies the server, so republish
      toolsets to use the new revision.
    </p>
    {#if pricingNotice}<Callout tone="success">{pricingNotice}</Callout>{/if}
    <div class="page-actions">
      <button
        class="button button-secondary"
        type="button"
        disabled={busy || !canPrice}
        onclick={() => void onSavePricing()}
      >
        Save pricing
      </button>
    </div>
  </fieldset>
{/if}

<style>
  fieldset {
    display: grid;
    gap: 1rem;
    min-width: 0;
    margin: 0;
    padding: 0;
  }
  legend {
    margin-bottom: 0.75rem;
    font-weight: 600;
  }
  ul {
    display: grid;
    gap: 0.75rem;
  }
  li {
    display: flex;
    flex-wrap: wrap;
    align-items: end;
    gap: 0.75rem;
    overflow-wrap: anywhere;
  }
</style>
