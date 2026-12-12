<script lang="ts">
  import { resolve } from '$app/paths';
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import type { PublicationForm } from './form.js';
  import type { ServerPricingForm } from '#lib/features/agents/servers/serverPricing.js';
  import { listServers, type MCPServer } from '#lib/features/agents/servers/serverApi.js';
  import type { ToolPin } from './publicationApi.js';

  let {
    form = $bindable(),
    server = $bindable(),
    serverID = $bindable(),
    pricing = $bindable(),
    servers,
    busy,
    canPrice,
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
    onChooseServer: () => void;
    onSavePricing: () => void;
    onAddTool: (name: string) => void;
  } = $props();

  const classificationLabels: Record<NonNullable<ToolPin['classification']>, string> = {
    read_only: 'Read-only',
    approval_required: 'Approval required'
  };
  const serverOptions = $derived(
    servers
      .filter((value) => value.project_id === form.project && value.enabled)
      .map((value) => ({ value: value.id, label: value.name }))
  );

  function classifyTool(alias: string, value: string) {
    const classification = value === 'read_only' || value === 'approval_required' ? value : undefined;
    form.tools = form.tools.map((tool) => (tool.alias === alias ? { ...tool, classification } : tool));
  }
</script>

<a class="text-button" href={resolve('mcp-servers')}> Register or manage MCP servers </a>

<SelectField
  label="Certified MCP server"
  placeholder="Choose a server"
  options={serverOptions}
  bind:value={serverID}
  onchange={onChooseServer}
/>
{#if server}
  <p class="section-help">
    Transport <code>{server.transport}</code>, MCP
    <code>{server.catalog.protocol_version}</code>, catalog
    <code>{server.catalog.digest}</code>
  </p>
  <div class="page-actions">
    {#each server.catalog.tools as tool (tool.name)}
      <Button
        small
        onclick={() => onAddTool(tool.name)}
        disabled={form.tools.length >= 128 ||
          form.tools.some((value) => value.server_id === server?.id && value.name === tool.name)}
      >
        Add {tool.name}
      </Button>
    {/each}
  </div>
{/if}
{#if form.tools.length}
  <ul>
    {#each form.tools as tool (tool.alias)}
      <li>
        <span>{tool.name} <code>{tool.revision_id}</code></span>
        <SelectField
          label="Execution classification"
          aria-label={`Execution classification for ${tool.name}`}
          placeholder="Unclassified"
          options={Object.entries(classificationLabels).map(([value, label]) => ({ value, label }))}
          value={tool.classification ?? ''}
          onchange={(event) => classifyTool(tool.alias, event.currentTarget.value)}
        />
        <Button
          variant="quiet"
          small
          onclick={() => (form.tools = form.tools.filter((value) => value.alias !== tool.alias))}
        >
          Remove
        </Button>
      </li>
    {/each}
  </ul>
{/if}
<p class="section-help">
  Each tool is pinned to its certified server revision, and a catalog change revokes its live access. Only tools marked
  read-only can run automatically in a gateway workflow.
</p>
{#if server && pricing}
  <fieldset class="stack">
    <legend>Tool pricing and limits</legend>
    <div class="form-grid">
      <InputField
        label="Server unit price (blank unpriced, 0 free)"
        inputmode="decimal"
        bind:value={pricing.unitPrice}
      />
      {#each server.catalog.tools as tool (tool.name)}
        <InputField label={`${tool.name} unit price`} inputmode="decimal" bind:value={pricing.toolPrices[tool.name]} />
      {/each}
      <InputField label="Server calls per minute" inputmode="numeric" bind:value={pricing.callsPerMinute} />
      <InputField label="Server max concurrency" inputmode="numeric" bind:value={pricing.maxConcurrency} />
      <InputField label="Per-key calls per minute" inputmode="numeric" bind:value={pricing.perKeyCallsPerMinute} />
      <InputField label="Per-key max concurrency" inputmode="numeric" bind:value={pricing.perKeyMaxConcurrency} />
    </div>
    <p class="section-help">
      Prices use the installation pricing currency and are pinned to the certified server revision. Saving recertifies
      the server, so republish toolsets to use the new revision.
    </p>
    <div class="page-actions">
      <Button disabled={busy || !canPrice} onclick={() => void onSavePricing()}>Save pricing</Button>
    </div>
  </fieldset>
{/if}

<style>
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
