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
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { selectActiveRoutes, routeQueries } from '#lib/domain/routes/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import {
    agentSubmissionFingerprint,
    ResourceRequestError,
    prepareAgentRequest,
    runAgentRequest,
    type AgentAction
  } from './lifecycle';

  import ResourceCredential from './ResourceCredential.svelte';
  import { registerFormDialogGuard } from '#lib/components/FormDialog.svelte';
  import { guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
  import { useResourceSessionKey } from './sessionKey.svelte.js';

  let { onChanged = () => {} }: { onChanged?: () => void } = $props();
  const mutation = useMutation<'definition'>();
  let section = $state<HTMLElement>();
  const routes = createQuery(() => ({ ...routeQueries.all(), select: selectActiveRoutes }));
  const eligible = $derived(
    (routes.data ?? []).filter((item) => item.latest_revision.operations.includes('agent_resource'))
  );
  let route = $state('');
  const initialDefinition = '{\n  "description": "My agent",\n  "system_instruction": "Give concise answers."\n}';
  let definition = $state(initialDefinition);
  let savedDefinition = $state(initialDefinition);
  const dirty = $derived(definition !== savedDefinition);
  let id = $state('');
  let result = $state('');
  let nextPage = $state('');
  let controller: AbortController | undefined;
  registerFormDialogGuard({ dirty: () => dirty, busy: () => mutation.busy });
  guardUnsavedChanges(() => dirty || mutation.busy);
  const sessionKey = useResourceSessionKey(() => {
    controller?.abort();
    controller = undefined;
    route = id = result = nextPage = '';
    definition = savedDefinition = initialDefinition;
  });
  const canCreate = $derived(
    !routes.isPending && !routes.isError && eligible.some((item) => item.slug === route) && !!sessionKey.value.trim()
  );

  $effect(() => {
    if (route && !eligible.some((item) => item.slug === route)) route = '';
  });

  function clearResponse() {
    result = nextPage = '';
    mutation.dismiss();
  }
  async function run(action: AgentAction, pageToken?: string) {
    if (mutation.busy || (action === 'create' && !canCreate)) return;
    const fingerprint = action === 'create' ? agentSubmissionFingerprint(route, definition) : null;
    if (fingerprint && !mutation.check(fingerprint)) return focusFormError(section);
    const prepared = prepareAgentRequest({ action, apiKey: sessionKey.value, route, id, body: definition, pageToken });
    if (!mutation.check(prepared)) return;
    const owner = new AbortController();
    controller = owner;
    const accept = (response: Awaited<ReturnType<typeof runAgentRequest>>) => {
      result = response.text || 'Resource deleted.';
      if (response.id) id = response.id;
      if (action === 'create') savedDefinition = definition;
      if (action === 'create' || action === 'delete') onChanged();
      nextPage = response.nextPageToken ?? '';
    };
    const feedback = {
      key: action === 'list' && pageToken ? 'list-next' : action,
      failure: (cause: unknown) => {
        if (owner.signal.aborted) return '';
        if (cause instanceof ResourceRequestError && cause.resourceId) id = cause.resourceId;
        return errorMessage(cause, 'The resource request could not be completed.');
      }
    };
    if (fingerprint) {
      await mutation.submit(
        [fingerprint.value, sessionKey.value.trim()],
        (_intent, submissionKey) => runAgentRequest(prepared.value, { submissionKey, signal: owner.signal }),
        accept,
        feedback
      );
    } else {
      await mutation.run(() => runAgentRequest(prepared.value, { signal: owner.signal }), accept, feedback);
    }
    if (controller === owner) controller = undefined;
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
    <ResourceCredential busy={mutation.busy} onChange={clearResponse} />
  </div>
  <div class="form-actions">
    <Button
      variant="primary"
      busy={mutation.key === 'list'}
      onclick={() => run('list')}
      disabled={mutation.busy || !sessionKey.value.trim()}
    >
      List my agents
    </Button>
    {#if nextPage}
      <Button busy={mutation.key === 'list-next'} onclick={() => run('list', nextPage)} disabled={mutation.busy}>
        Next page
      </Button>
    {/if}
    {#if mutation.busy}<Button variant="quiet" onclick={() => controller?.abort()}>Stop waiting</Button>{/if}
  </div>
  <Advanced label="Create or manage an agent by ID" defer={false} open={Boolean(mutation.fieldErrors.definition)}>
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
        disabled={mutation.busy}
      />
    </QueryView>
    <JsonField
      label="Agent definition (JSON)"
      rootType="object"
      error={mutation.fieldErrors.definition}
      template={'{\n  "description": "My agent",\n  "system_instruction": "Give concise answers."\n}'}
      rows={7}
      bind:value={definition}
      disabled={mutation.busy}
    />
    <div class="form-actions">
      <Button
        variant="primary"
        busy={mutation.key === 'create'}
        onclick={() => run('create')}
        disabled={mutation.busy || !canCreate}
      >
        Create agent
      </Button>
    </div>
    <InputField
      label="Agent resource ID"
      class="mono"
      bind:value={id}
      disabled={mutation.busy}
      placeholder="agent_resource_…"
    />
    <div class="form-actions">
      <Button
        busy={mutation.key === 'get'}
        onclick={() => run('get')}
        disabled={mutation.busy || !id || !sessionKey.value}
      >
        Inspect agent
      </Button>
      <Button
        variant="danger"
        busy={mutation.key === 'delete'}
        onclick={confirmDelete}
        disabled={mutation.busy || !id || !sessionKey.value}
      >
        Delete agent
      </Button>
    </div>
  </Advanced>
  {#if mutation.busy}<p class="inline-status" role="status">Waiting for the resource operation…</p>{/if}
  <FormErrorSummary message={mutation.error} />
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
