<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { resolve } from '$app/paths';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { normalizeDecimal, validated } from '#lib/editing/validation.js';
  import { stateTitle } from '#lib/format.js';
  import type { components } from '#lib/management/schema.js';
  import { getToolCall, resolveToolCall } from './activityApi.js';
  import { agentKeys } from '#lib/features/agents/queries.js';

  type ResolveField = 'evidence' | 'cost' | 'charge' | 'reviewed';

  let { callID }: { callID: string } = $props();
  const id = $props.id();
  const reviewedErrorId = `${id}-reviewed-error`;
  const access = useRole();
  const client = useQueryClient();
  const action = useMutation<ResolveField>();
  const call = createQuery(() => ({
    queryKey: agentKeys.call(callID),
    queryFn: ({ signal }) => getToolCall(callID, signal),
    retry: false
  }));
  type Outcome = components['schemas']['MCPToolCallResolveRequest']['outcome'];
  const outcomeLabels: Record<Outcome, string> = { settled: 'Settled', not_accepted: 'Not accepted' };
  let outcome = $state<Outcome>('settled');
  let evidence = $state('');
  let cost = $state('0');
  let charge = $state('0');
  let reviewed = $state(false);
  const sha256Pattern = /^[a-f0-9]{64}$/;
  const amountPattern = /^[0-9]+(\.[0-9]+)?$/;

  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    const digest = evidence.trim().toLowerCase();
    const observedCost = normalizeDecimal(cost);
    const observedCharge = normalizeDecimal(charge);
    const fieldErrors: Partial<Record<ResolveField, string>> = {};
    if (!sha256Pattern.test(digest)) {
      fieldErrors.evidence = 'Enter a 64-character hex SHA-256 evidence digest.';
    }
    if (outcome === 'settled') {
      if (!amountPattern.test(observedCost)) {
        fieldErrors.cost = 'Observed cost must be a non-negative decimal number.';
      }
      if (!amountPattern.test(observedCharge)) {
        fieldErrors.charge = 'Observed charge must be a non-negative decimal number.';
      }
    }
    if (!reviewed) {
      fieldErrors.reviewed = 'Confirm that you reviewed the evidence and amounts.';
    }
    const checked = validated(fieldErrors, () => ({
      outcome,
      evidence_digest: digest,
      ...(outcome === 'settled' ? { observed_cost: observedCost, observed_charge: observedCharge } : {})
    }));
    if (!action.check(checked)) {
      await focusFormError(form);
      return;
    }
    const accepted = await action.submit(
      { id: callID, body: checked.value },
      (input, requestId) => resolveToolCall(input.id, input.body, requestId),
      async () => {
        notify('Resolution recorded');
        await client.invalidateQueries({ queryKey: agentKeys.call(callID) });
        await client.invalidateQueries({ queryKey: agentKeys.allToolCalls });
        await client.invalidateQueries({ queryKey: agentKeys.allExposures });
      }
    );
    if (!accepted) await focusFormError(form);
  }
</script>

<PageTitle title="Tool call" />
<PageHeader title="Tool call" back={{ href: resolve('activity/tool-calls'), label: 'All tool calls' }} />
<QueryView query={call} loading="Loading tool call…" updating={call.isFetching}>
  {#if call.data}
    <p class="section">
      Outcome <StatusBadge label={stateTitle(call.data.status)} />
    </p>
    <CodeBlock label="Tool call details">{JSON.stringify(call.data, null, 2)}</CodeBlock>
    {#if call.data.status === 'outcome_unknown' && access.allows('POST /api/v1/mcp-tool-calls/{call_id}/resolve')}
      <form novalidate class="card form-card" onsubmit={submit}>
        <h2>Resolve reserved amounts</h2>
        <fieldset disabled={action.busy}>
          <SelectField label="Outcome" bind:value={outcome} options={outcomeLabels} />
          <InputField
            label="Evidence SHA256 digest"
            required
            bind:value={evidence}
            error={action.fieldErrors.evidence}
          />
          {#if outcome === 'settled'}
            <InputField label="Observed cost" required bind:value={cost} error={action.fieldErrors.cost} />
            <InputField label="Observed charge" required bind:value={charge} error={action.fieldErrors.charge} />
          {/if}
          <div class="form-field">
            <CheckField
              label="I reviewed the evidence and amounts"
              required
              bind:checked={reviewed}
              aria-invalid={action.fieldErrors.reviewed ? 'true' : undefined}
              aria-describedby={action.fieldErrors.reviewed ? reviewedErrorId : undefined}
            />
            <FieldError id={reviewedErrorId} message={action.fieldErrors.reviewed} />
          </div>
        </fieldset>
        <FormErrorSummary message={action.error} />
        <div class="page-actions">
          <Button variant="primary" type="submit" busy={action.busy}>Resolve call</Button>
        </div>
      </form>
    {/if}
  {/if}
</QueryView>
