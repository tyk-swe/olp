<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { resolve } from '$app/paths';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { stateTitle } from '#lib/format.js';
  import type { components } from '#lib/management/schema.js';
  import { getToolCall, resolveToolCall } from './activityApi';
  import { agentKeys } from './agentKeys';
  let { callID }: { callID: string } = $props();
  const access = useRole();
  const client = useQueryClient();
  const action = useMutation();
  const call = createQuery(() => ({
    queryKey: agentKeys.call(callID),
    queryFn: ({ signal }) => getToolCall(callID, signal),
    retry: false
  }));
  type Outcome = components['schemas']['MCPToolCallResolveRequest']['outcome'];
  const outcomeLabels: Record<Outcome, string> = {
    settled: 'Settled',
    not_accepted: 'Not accepted'
  };
  let outcome = $state<Outcome>('settled');
  let evidence = $state('');
  let cost = $state('0');
  let charge = $state('0');
  async function submit(event: SubmitEvent) {
    event.preventDefault();
    const body = {
      outcome,
      evidence_digest: evidence,
      ...(outcome === 'settled'
        ? { observed_cost: cost, observed_charge: charge }
        : {})
    };
    await action.submit(
      { id: callID, body },
      (input, requestId) => resolveToolCall(input.id, input.body, requestId),
      async () => {
        notify('Resolution recorded');
        await client.invalidateQueries({ queryKey: agentKeys.call(callID) });
        await client.invalidateQueries({ queryKey: agentKeys.allToolCalls });
        await client.invalidateQueries({ queryKey: agentKeys.allExposures });
      }
    );
  }
</script>

<PageTitle title="Tool call" />
<PageHeader
  title="Tool call"
  back={{ href: resolve('activity/tool-calls'), label: 'All tool calls' }}
/>
<QueryView query={call} loading="Loading tool call…" updating={call.isFetching}>
  {#if call.data}
    <p class="section">
      Outcome <span class="badge">{stateTitle(call.data.status)}</span>
    </p>
    <pre class="code-block">{JSON.stringify(call.data, null, 2)}</pre>
    {#if call.data.status === 'outcome_unknown' && access.allows('POST /api/v1/mcp-tool-calls/{call_id}/resolve')}
      <form class="card form-card" onsubmit={submit}>
        <h2>Resolve reserved amounts</h2>
        <p class="inline-status">
          Review upstream evidence before resolving this call. Resolution
          settles the held amounts or records proof that the upstream never
          accepted the call.
        </p>
        <label class="form-field">
          Outcome<select bind:value={outcome}>
            {#each Object.entries(outcomeLabels) as [value, label] (value)}
              <option {value}>{label}</option>
            {/each}
          </select>
        </label>
        <label class="form-field">
          Evidence SHA256 digest<input
            required
            pattern={'[a-f0-9]{64}'}
            bind:value={evidence}
          />
        </label>
        {#if outcome === 'settled'}
          <label class="form-field">
            Observed cost<input
              required
              pattern="[0-9]+(\.[0-9]+)?"
              bind:value={cost}
            />
          </label>
          <label class="form-field">
            Observed charge<input
              required
              pattern="[0-9]+(\.[0-9]+)?"
              bind:value={charge}
            />
          </label>
        {/if}
        <label class="check-field">
          <input type="checkbox" required />I reviewed the evidence and amounts
        </label>
        <div class="page-actions">
          <button
            class="button button-primary"
            disabled={action.busy}
            aria-busy={action.busy}
          >
            Resolve call
          </button>
        </div>
      </form>
    {/if}
  {/if}
</QueryView>
{#if action.error}<p class="inline-problem" role="alert">{action.error}</p>{/if}
