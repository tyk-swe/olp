<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { selectActiveRoutes, routeQueries } from '#lib/domain/routes/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import { defaultAgentDefinition, useAgentResourceExecutor } from './agentExecution.svelte.js';
  import type { AgentAction } from './lifecycle';

  import ResourceCredential from './ResourceCredential.svelte';
  import { registerFormDialogGuard } from '#lib/components/FormDialog.svelte';
  import { guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
  import { useResourceSessionKey } from './sessionKey.svelte.js';

  let { onChanged = () => {} }: { onChanged?: () => void } = $props();
  const agentExecutor = useAgentResourceExecutor();
  let section = $state<HTMLElement>();
  const routes = createQuery(() => ({ ...routeQueries.all(), select: selectActiveRoutes }));
  const eligible = $derived(
    (routes.data ?? []).filter((item) => item.latest_revision.operations.includes('agent_resource'))
  );
  let route = $state('');
  let definition = $state(defaultAgentDefinition);
  let savedDefinition = $state(defaultAgentDefinition);
  const dirty = $derived(definition !== savedDefinition);
  let id = $state('');
  let result = $state('');
  let nextPage = $state('');
  registerFormDialogGuard({ dirty: () => dirty, busy: () => agentExecutor.busy });
  guardUnsavedChanges(() => dirty || agentExecutor.busy);
  const sessionKey = useResourceSessionKey(() => {
    agentExecutor.abort();
    route = id = result = nextPage = '';
    definition = savedDefinition = defaultAgentDefinition;
  });
  const canCreate = $derived(
    !routes.isPending && !routes.isError && eligible.some((item) => item.slug === route) && !!sessionKey.value.trim()
  );

  $effect(() => {
    if (route && !eligible.some((item) => item.slug === route)) route = '';
  });

  function clearResponse() {
    result = nextPage = '';
    agentExecutor.dismiss();
  }
  async function run(action: AgentAction, pageToken?: string) {
    if (agentExecutor.busy || (action === 'create' && !canCreate)) return;
    await agentExecutor.execute(
      { action, apiKey: sessionKey.value, route, id, body: definition, pageToken },
      {
        onInvalidField: () => focusFormError(section),
        onResponse: (response) => {
          result = response.text || 'Resource deleted.';
          if (response.id) id = response.id;
          if (action === 'create') savedDefinition = definition;
          if (action === 'create' || action === 'delete') onChanged();
          nextPage = response.nextPageToken ?? '';
        },
        onError: (error) => {
          if (error.resourceId) id = error.resourceId;
        }
      }
    );
  }

  const confirmDelete = async () => {
    if (
      await confirmAction({
        title: `Delete agent ${id}?`,
        body: 'This asks the provider to delete the agent.',
        confirmLabel: 'Delete agent',
        danger: true
      })
    )
      await run('delete');
  };
</script>

<section bind:this={section} class="card stack-card" aria-labelledby="agent-resources-title">
  <div>
    <h2 id="agent-resources-title">Managed agents</h2>
  </div>
  <div class="resource-fields">
    <ResourceCredential busy={agentExecutor.busy} onChange={clearResponse} />
  </div>
  <div class="form-actions">
    <Button
      variant="primary"
      busy={agentExecutor.key === 'list'}
      onclick={() => run('list')}
      disabled={agentExecutor.busy || !sessionKey.value.trim()}
    >
      List my agents
    </Button>
    {#if nextPage}
      <Button
        busy={agentExecutor.key === 'list-next'}
        onclick={() => run('list', nextPage)}
        disabled={agentExecutor.busy}
      >
        Next page
      </Button>
    {/if}
    {#if agentExecutor.busy}<Button variant="quiet" onclick={() => agentExecutor.abort()}>Stop waiting</Button>{/if}
  </div>
  <Advanced label="Create or manage an agent by ID" defer={false} open={Boolean(agentExecutor.fieldErrors.definition)}>
    <QueryView
      query={routes}
      loading="Loading published routes…"
      failure={errorMessage(routes.error, 'Routes could not be loaded.')}
      compact
      emptyWhen={eligible.length === 0}
    >
      {#snippet empty()}
        <p class="section-help">Publish a strict Gemini managed-agent route to enable creation.</p>
      {/snippet}
      <SelectField
        label="Published route"
        placeholder="Choose a route"
        options={eligible.map((item) => ({ value: item.slug, label: item.slug }))}
        bind:value={route}
        disabled={agentExecutor.busy}
      />
    </QueryView>
    <JsonField
      label="Agent definition (JSON)"
      rootType="object"
      error={agentExecutor.fieldErrors.definition}
      template={defaultAgentDefinition}
      rows={7}
      bind:value={definition}
      disabled={agentExecutor.busy}
    />
    <div class="form-actions">
      <Button
        variant="primary"
        busy={agentExecutor.key === 'create'}
        onclick={() => run('create')}
        disabled={agentExecutor.busy || !canCreate}
      >
        Create agent
      </Button>
    </div>
    <InputField
      label="Agent resource ID"
      class="mono"
      bind:value={id}
      disabled={agentExecutor.busy}
      placeholder="agent_resource_…"
    />
    <div class="form-actions">
      <Button
        busy={agentExecutor.key === 'get'}
        onclick={() => run('get')}
        disabled={agentExecutor.busy || !id || !sessionKey.value}
      >
        Inspect agent
      </Button>
      <Button
        variant="danger"
        busy={agentExecutor.key === 'delete'}
        onclick={confirmDelete}
        disabled={agentExecutor.busy || !id || !sessionKey.value}
      >
        Delete agent
      </Button>
    </div>
  </Advanced>
  {#if agentExecutor.busy}<p class="inline-status" role="status">Waiting for the resource operation…</p>{/if}
  <FormErrorSummary message={agentExecutor.error} />
  {#if result}
    <CodeBlock label="Agent resource result">{result}</CodeBlock>
  {/if}
</section>

<style>
  .resource-fields {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 15rem), 1fr));
    align-items: start;
    gap: var(--space);
  }
</style>
