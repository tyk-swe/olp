<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { stateLabel } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { RequestDetail } from '#lib/features/usage/history/api.js';
  import RequestFacts from './RequestFacts.svelte';
  import RequestCapturedPayload from './RequestCapturedPayload.svelte';
  import AttemptTimeline from './AttemptTimeline.svelte';
  let { detail }: { detail: CreateQueryResult<RequestDetail> } = $props();

  const cacheReasonLabels = new Map(
    Object.entries({
      no_store: 'Caller opted out (no-store)',
      refresh: 'Caller requested a refresh (no-cache)',
      multiple_choices: 'More than one response choice',
      backend_unavailable: 'Cache backend unavailable'
    } satisfies Record<NonNullable<RequestDetail['cache_lookup_reason']>, string>)
  );
</script>

<QueryView
  query={detail}
  loading="Loading request timeline…"
  failure={errorMessage(detail.error, 'The request timeline could not be loaded.')}
  retryLabel="Try again"
>
  {#if detail.data}
    {#if detail.data.cache_result}
      {@const cacheReason =
        cacheReasonLabels.get(detail.data.cache_lookup_reason ?? '') ??
        (detail.data.cache_result === 'bypass' ? 'Reason not recorded' : null)}
      <p class="muted">
        Response cache: {detail.data.cache_result}
        {#if cacheReason}
          · {cacheReason}{/if}
      </p>
    {/if}
    {#if detail.data.budget_boundary}
      <Callout tone="danger" live="polite">
        Cost budget exhausted: {stateLabel(detail.data.budget_boundary)}.
      </Callout>
    {/if}
    <RequestFacts data={detail.data} />
    <RequestCapturedPayload data={detail.data} />
    <AttemptTimeline data={detail.data} />
  {/if}
</QueryView>
