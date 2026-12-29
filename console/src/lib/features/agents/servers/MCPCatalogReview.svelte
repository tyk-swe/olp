<script lang="ts">
  import { restoreFocusAfterUnmount } from '#lib/a11y/focusHandoff.js';
  import Button from '#lib/components/Button.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { useQueryClient } from '@tanstack/svelte-query';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
  import { stateLabel } from '#lib/format.js';
  import { approveServerCatalog, previewServerCatalog, type MCPCatalogPreview, type MCPServer } from './serverApi.js';
  import { agentKeys } from '#lib/features/agents/queries.js';

  let { current, onsaved }: { current: MCPServer; onsaved: (server: MCPServer) => Promise<void> } = $props();
  let panel = $state<HTMLElement>();
  type Mapping = NonNullable<MCPCatalogPreview['mapping_changes']>[number]['saved'];
  let review = $state<MCPCatalogPreview | null>(null);
  const client = useQueryClient();
  const preview = useAction();
  const approval = useMutation(async () => {
    review = null;
    await client.invalidateQueries({ queryKey: agentKeys.servers() });
  });
  const busy = $derived(preview.busy || approval.busy);
  const unchanged = $derived(
    review !== null &&
      review.discovered_digest === review.saved_digest &&
      review.discovered_protocol_version === review.saved_protocol_version
  );

  export function isBusy() {
    return busy;
  }

  guardUnsavedChanges(() => busy, {
    includeSearch: true,
    title: 'Leave while catalog request is running?',
    body: 'A live catalog request is still in progress. Leave this tab anyway?',
    confirmLabel: 'Leave anyway'
  });

  const toolChanges = $derived(
    review?.modified.filter((tool) => tool.changed_fields.some((field) => field !== 'request_mapping')) ?? []
  );

  function runPreview() {
    return preview.run(
      () => previewServerCatalog(current.id),
      (value) => {
        approval.reset();
        review = value;
      }
    );
  }
  async function runApproval(origin: HTMLButtonElement) {
    if (!review) return;
    await approval.submit(
      review,
      (input, requestId) => approveServerCatalog(input, requestId),
      async (server) => {
        review = null;
        await onsaved(server);
      }
    );
    // Preview remains disabled until the saved server and its queries have refreshed.
    if (!review) void restoreFocusAfterUnmount('[data-preview-catalog]', { origin, container: panel });
  }
  const schema = (value: unknown) => JSON.stringify(value, null, 2);
</script>

{#snippet requestMapping(label: string, mapping: Mapping)}
  <div class="mapping">
    <strong>{label}</strong>
    {#if mapping}
      <code>{mapping.method} {mapping.path}</code>
      {#if mapping.operation_id}<span>Operation <code>{mapping.operation_id}</code></span>{/if}
      {#each mapping.parameters ?? [] as parameter (parameter.property_name)}
        <span>
          <code>{parameter.property_name}</code> → {parameter.in} <code>{parameter.name}</code>{parameter.required
            ? ' (required)'
            : ''}
        </span>
      {/each}
      {#if mapping.body_media_type}
        <span>
          Body <code>{mapping.body_media_type}</code> from
          {#if mapping.body_is_root}remaining arguments{:else}<code>{mapping.body_property}</code>{/if}
        </span>
      {:else}
        <span>No request body</span>
      {/if}
    {:else}
      <span>No operation</span>
    {/if}
  </div>
{/snippet}

<section class="stack-card" bind:this={panel}>
  <h3>Live catalog review</h3>
  <div class="page-actions">
    <Button data-preview-catalog disabled={busy} aria-busy={preview.busy} onclick={runPreview}>
      {review ? 'Preview again' : 'Preview live catalog'}
    </Button>
  </div>
  {#if preview.busy}
    <p class="inline-status" role="status">Contacting the MCP server.</p>
  {/if}
  <FormErrorSummary message={preview.error} />
  {#if review}
    <p class="inline-status" role="status">
      Certified revision {review.revision} uses protocol
      {review.saved_protocol_version} with digest
      <code>{review.saved_digest}</code>. The live server uses protocol
      {review.discovered_protocol_version} with digest
      <code>{review.discovered_digest}</code>.
    </p>
    {#if unchanged}
      <p role="status">The live catalog matches the certified catalog.</p>
    {/if}
    {#if review.mapping_changes?.length}
      <h4>REST request changes</h4>
      <p>Review the requests each tool will send to <code>{current.endpoint}</code> after certification.</p>
      {#each review.mapping_changes as change (change.tool_name)}
        <section class="stack-card">
          <h5><code>{change.tool_name}</code></h5>
          <div class="mapping-pair">
            {@render requestMapping('Certified request', change.saved)}
            {@render requestMapping('Proposed request', change.discovered)}
          </div>
        </section>
      {/each}
    {/if}
    {#if review.added.length}
      <h4>Added tools</h4>
      {#each review.added as tool (tool.name)}
        <details>
          <summary><code>{tool.name}</code></summary>
          <p>{tool.description}</p>
          <CodeBlock label={`Input schema for added tool ${tool.name}`}>{schema(tool.input_schema)}</CodeBlock>
        </details>
      {/each}
    {/if}
    {#if review.removed.length}
      <h4>Removed tools</h4>
      {#each review.removed as tool (tool.name)}
        <details>
          <summary><code>{tool.name}</code></summary>
          <p>{tool.description}</p>
          <CodeBlock label={`Input schema for removed tool ${tool.name}`}>{schema(tool.input_schema)}</CodeBlock>
        </details>
      {/each}
    {/if}
    {#if toolChanges.length}
      <h4>Modified tools</h4>
      {#each toolChanges as tool (tool.name)}
        <details>
          <summary>
            <code>{tool.name}</code> changed
            {tool.changed_fields.map((field) => stateLabel(field)).join(' and ')}
          </summary>
          <p>Certified description: {tool.saved_description}</p>
          <p>Live description: {tool.discovered_description}</p>
          <p>Certified input schema</p>
          <CodeBlock label={`Certified input schema for ${tool.name}`}>{schema(tool.saved_input_schema)}</CodeBlock>
          <p>Live input schema</p>
          <CodeBlock label={`Live input schema for ${tool.name}`}>{schema(tool.discovered_input_schema)}</CodeBlock>
        </details>
      {/each}
    {/if}
    {#if review.toolsets.length}
      <h4>Published toolsets pinning this server</h4>
      <p>
        Approval creates a new server revision. These toolsets serve this server's tools again only after they are
        republished.
      </p>
      <ul>
        {#each review.toolsets as toolset (toolset.id)}
          <li>{toolset.name} uses {toolset.tools.join(', ')}</li>
        {/each}
      </ul>
    {/if}
    {#if !unchanged}
      <div class="page-actions">
        <Button
          variant="primary"
          disabled={busy}
          aria-busy={approval.busy}
          onclick={(event) => void runApproval(event.currentTarget)}
        >
          Approve and certify
        </Button>
      </div>
    {/if}
  {/if}
  <FormErrorSummary message={approval.error} />
</section>

<style>
  .mapping-pair {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 15rem), 1fr));
    gap: 1rem;
  }

  .mapping {
    display: grid;
    align-content: start;
    gap: 0.375rem;
    min-width: 0;
    overflow-wrap: anywhere;
  }
</style>
