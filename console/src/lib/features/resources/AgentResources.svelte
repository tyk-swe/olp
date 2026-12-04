<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { selectActiveRoutes } from '#lib/domain/routes/activeRoutes.js';
  import { routeQueries } from '#lib/domain/routes/queries.js';
  import { errorMessage } from '#lib/management/http.js';
  import { validateAgentDefinition } from './agentDraft';
  import {
    ResourceRequestError,
    prepareAgentRequest,
    runAgentRequest,
    type AgentAction
  } from './lifecycle';

  const mutation = useMutation<'definition'>();
  let section = $state<HTMLElement>();
  const routes = createQuery(() => ({
    ...routeQueries.all(),
    select: selectActiveRoutes
  }));
  const eligible = $derived(
    (routes.data ?? []).filter((item) =>
      item.latest_revision.operations.includes('agent_resource')
    )
  );
  let apiKey = $state('');
  let route = $state('');
  let definition = $state(
    '{\n  "description": "My agent",\n  "system_instruction": "Give concise answers."\n}'
  );
  let id = $state('');
  let result = $state('');
  let nextPage = $state('');
  let controller: AbortController | undefined;
  const canCreate = $derived(
    !routes.isPending &&
      !routes.isError &&
      eligible.some((item) => item.slug === route) &&
      !!apiKey.trim()
  );

  usePrincipalLifetime(() => {
    controller?.abort();
    controller = undefined;
    apiKey = route = id = result = nextPage = '';
  });

  $effect(() => {
    if (route && !eligible.some((item) => item.slug === route)) route = '';
  });

  async function run(action: AgentAction, pageToken?: string) {
    if (mutation.busy || (action === 'create' && !canCreate)) return;
    const fingerprint =
      action === 'create' ? validateAgentDefinition(route, definition) : null;
    if (fingerprint && !mutation.check(fingerprint)) {
      if (section) await focusFormError(section);
      return;
    }
    const prepared = prepareAgentRequest({
      action,
      apiKey,
      route,
      id,
      body: definition,
      pageToken
    });
    if (!mutation.check(prepared)) return;
    const owner = new AbortController();
    controller = owner;
    const accept = (response: Awaited<ReturnType<typeof runAgentRequest>>) => {
      result = response.text || 'Resource deleted.';
      if (response.id) id = response.id;
      nextPage = response.nextPageToken ?? '';
    };
    const feedback = {
      key: action,
      failure: (cause: unknown) => {
        if (owner.signal.aborted) return '';
        if (cause instanceof ResourceRequestError && cause.resourceId)
          id = cause.resourceId;
        return errorMessage(
          cause,
          'The resource request could not be completed.'
        );
      }
    };
    if (fingerprint) {
      await mutation.submit(
        [fingerprint.value, apiKey.trim()],
        (_intent, submissionKey) =>
          runAgentRequest(prepared.value, {
            submissionKey,
            signal: owner.signal
          }),
        accept,
        feedback
      );
    } else {
      await mutation.run(
        () => runAgentRequest(prepared.value, { signal: owner.signal }),
        accept,
        feedback
      );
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

<section
  bind:this={section}
  class="card stack-card"
  aria-labelledby="agent-resources-title"
>
  <div>
    <h2 id="agent-resources-title">Managed agents</h2>
    <p class="section-help">
      Create and manage Gemini agent definitions with an inference API key. The
      key stays in this page until you leave.
    </p>
  </div>
  <div class="resource-fields">
    <FormField label="Inference API key" error={undefined}>
      {#snippet control(attributes)}
        <input
          {...attributes}
          type="password"
          autocomplete="off"
          bind:value={apiKey}
          disabled={mutation.busy}
        />
      {/snippet}
    </FormField>
    <QueryView
      query={routes}
      loading="Loading published routes…"
      failure={errorMessage(routes.error, 'Routes could not be loaded.')}
      compact
      emptyWhen={eligible.length === 0}
    >
      {#snippet empty()}
        <p class="section-help">
          Publish a strict Gemini managed-agent route to enable creation.
        </p>
      {/snippet}
      <FormField label="Published route" error={undefined}>
        {#snippet control(attributes)}
          <select {...attributes} bind:value={route} disabled={mutation.busy}>
            <option value="">Choose a route</option>
            {#each eligible as item (item.slug)}<option value={item.slug}>
                {item.slug}
              </option>{/each}
          </select>
        {/snippet}
      </FormField>
    </QueryView>
  </div>
  <FormField
    label="Agent definition (JSON)"
    error={mutation.fieldErrors.definition}
  >
    {#snippet control(attributes)}
      <textarea
        {...attributes}
        class="mono"
        rows="7"
        bind:value={definition}
        disabled={mutation.busy}
        spellcheck="false"></textarea>
    {/snippet}
  </FormField>
  <div class="form-actions">
    <button
      class="button button-primary"
      type="button"
      onclick={() => run('create')}
      disabled={mutation.busy || !canCreate}
    >
      Create agent
    </button>
    <button
      class="button button-secondary"
      type="button"
      onclick={() => run('list')}
      disabled={mutation.busy || !apiKey}
    >
      List my agents
    </button>
  </div>
  <FormField label="Agent resource ID" error={undefined}>
    {#snippet control(attributes)}
      <input
        {...attributes}
        class="mono"
        bind:value={id}
        disabled={mutation.busy}
        placeholder="agent_resource_…"
      />
    {/snippet}
  </FormField>
  <div class="form-actions">
    <button
      class="button button-secondary"
      type="button"
      onclick={() => run('get')}
      disabled={mutation.busy || !id || !apiKey}
    >
      Inspect agent
    </button>
    <button
      class="button button-danger"
      type="button"
      onclick={confirmDelete}
      disabled={mutation.busy || !id || !apiKey}
    >
      Delete agent
    </button>
    {#if nextPage}<button
        class="button button-secondary"
        type="button"
        onclick={() => run('list', nextPage)}
        disabled={mutation.busy}
      >
        Next page
      </button>{/if}
    {#if mutation.busy}<button
        class="button button-quiet"
        type="button"
        onclick={() => controller?.abort()}
      >
        Stop waiting
      </button>{/if}
  </div>
  {#if mutation.busy}<p class="inline-status" role="status">
      Waiting for the resource operation…
    </p>{/if}
  {#if mutation.error}<Callout tone="danger">{mutation.error}</Callout>{/if}
  {#if result}
    <!-- svelte-ignore a11y_no_noninteractive_tabindex (Keyboard focus enables scrolling the complete result.) -->
    <pre
      class="code-block"
      aria-label="Agent resource result"
      tabindex="0">{result}</pre>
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
