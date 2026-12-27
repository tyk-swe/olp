<script lang="ts">
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import EntityLink from '#lib/components/EntityLink.svelte';
  import { apiKeyKeys, getApiKey } from '#lib/domain/api-keys/api.js';
  import { lookupRoute, routeKeys } from '#lib/domain/routes/api.js';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { formatCost, formatDate, formatInteger, stateTitle, statusLabel, statusTone } from '#lib/format.js';
  import { UUID } from '#lib/listing/filters.js';
  import type { RequestDetail } from '#lib/features/usage/history/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';

  let { data }: { data: RequestDetail } = $props();

  const role = useRole();
  const routeLookup = createQuery(() => {
    const route = data.route?.trim() ?? '';
    const canRead = UUID.test(route) ? role.allows('GET /api/v1/routes/{route_id}') : role.allows('GET /api/v1/routes');
    return {
      queryKey: routeKeys.lookup(route),
      queryFn: ({ signal }) => lookupRoute(route, signal),
      enabled: Boolean(route) && canRead
    };
  });
  const keyLookup = createQuery(() => {
    const keyId = data.api_key_id?.trim() ?? '';
    return {
      queryKey: apiKeyKeys.detail(keyId),
      queryFn: ({ signal }) => getApiKey(keyId, signal),
      enabled: Boolean(keyId) && role.allows('GET /api/v1/api-keys/{api_key_id}')
    };
  });

  const resolvedRoute = $derived(routeLookup.data ?? null);
  const resolvedKey = $derived(keyLookup.data ?? null);
</script>

<section class="metric-grid" aria-label="Request summary">
  <article class="card metric-card">
    <p>Status</p>
    <strong>
      <StatusBadge
        tone={statusTone(data.status_code, data.error_class)}
        label={statusLabel(data.status_code, data.error_class)}
      />
    </strong>
  </article>
  <article class="card metric-card">
    <p>Total latency</p>
    <strong>
      {data.total_latency_ms == null ? '—' : `${data.total_latency_ms} ms`}
    </strong>
  </article>
  <article class="card metric-card">
    <p>First byte</p>
    <strong>
      {data.first_byte_ms == null ? '—' : `${data.first_byte_ms} ms`}
    </strong>
  </article>
  <article class="card metric-card">
    <p>Estimated cost</p>
    <strong class:unpriced={data.unpriced}>
      {formatCost(data.estimated_cost, data.currency)}
    </strong>
    {#if data.charge != null}<small>
        Charge {formatCost(data.charge, data.currency)}
      </small>{/if}
    {#if data.unpriced}<small class="unpriced"> Unpriced. No published price covered part of this request. </small>{/if}
    {#if data.estimated_cost != null}<details>
        <summary>Exact amount</summary>
        <p>{data.estimated_cost} {data.currency ?? ''}</p>
      </details>{/if}
  </article>
  {#if (data.feedback_count ?? 0) > 0 && data.feedback_score != null}
    <article class="card metric-card">
      <p>Feedback</p>
      <strong>
        {data.feedback_score > 0 ? `+${data.feedback_score.toFixed(2)}` : data.feedback_score.toFixed(2)}
      </strong>
      <small>{data.feedback_count} {data.feedback_count === 1 ? 'signal' : 'signals'}</small>
    </article>
  {/if}
  {#if data.attribution?.session}
    <article class="card metric-card">
      <p>Session</p>

      <strong>
        <a href={resolve(`requests?session_id=${encodeURIComponent(data.attribution.session)}`)} class="mono">
          {data.attribution.session}
        </a>
      </strong>

      <span>Requests in this session</span>
    </article>
  {/if}
</section>

<section class="card request-facts" aria-labelledby="decision-title">
  <h2 id="decision-title">Route decision</h2>
  <dl class="stack">
    <div>
      <dt>Request ID</dt>
      <dd class="mono">{data.id}</dd>
    </div>
    {#if data.trace_id}
      <div>
        <dt>Trace ID</dt>
        <dd class="mono">
          <a href={resolve(`traces/${encodeURIComponent(data.trace_id)}`)}>
            {data.trace_id}
          </a>
          <small class="id-meta">
            <CopyButton value={data.trace_id} label="Copy ID" context={`trace ${data.trace_id}`} />
            {#if data.trace_url}
              <a href={data.trace_url} target="_blank" rel="noreferrer">External trace</a>
            {/if}
          </small>
        </dd>
      </div>
    {/if}
    <div>
      <dt>Route</dt>
      <dd>
        {#if resolvedRoute}
          <a href={resolve(`routes/${resolvedRoute.id}`)}>{resolvedRoute.slug}</a>
          <small class="id-meta">
            <span class="mono">{resolvedRoute.id}</span>
            <CopyButton value={resolvedRoute.id} label="Copy ID" context={`route ${resolvedRoute.id}`} />
          </small>
        {:else}
          {data.route}
        {/if}
      </dd>
    </div>
    <div>
      <dt>Operation</dt>
      <dd>{stateTitle(data.operation)}</dd>
    </div>
    <div>
      <dt>Client surface</dt>
      <dd>{data.surface}</dd>
    </div>
    <div>
      <dt>Configuration version</dt>
      <dd class="mono">{data.runtime_generation_id}</dd>
    </div>
    <div>
      <dt>API key</dt>
      <dd>
        {#if resolvedKey}
          <a href={resolve(`keys/${resolvedKey.id}`)}>{resolvedKey.name}</a>
          <small class="id-meta">
            <span class="mono">{resolvedKey.id}</span>
            <CopyButton value={resolvedKey.id} label="Copy ID" context={`API key ${resolvedKey.id}`} />
          </small>
        {:else if data.api_key_id}
          <span class="id-meta">
            <span class="mono">{data.api_key_id}</span>
            <CopyButton value={data.api_key_id} label="Copy ID" context={`API key ${data.api_key_id}`} />
          </span>
        {:else}
          —
        {/if}
      </dd>
    </div>
    <div>
      <dt>Input tokens</dt>
      <dd>{formatInteger(data.input_tokens)}</dd>
    </div>
    <div>
      <dt>Cached input tokens</dt>
      <dd>{formatInteger(data.cached_input_tokens)}</dd>
    </div>
    <div>
      <dt>Cache write tokens</dt>
      <dd>
        {formatInteger(data.cache_write_input_tokens)}
        {#if data.cache_write_5m_input_tokens || data.cache_write_1h_input_tokens}
          <small>
            5m {formatInteger(data.cache_write_5m_input_tokens)} · 1h {formatInteger(data.cache_write_1h_input_tokens)}
          </small>
        {/if}
      </dd>
    </div>
    <div>
      <dt>Output tokens</dt>
      <dd>{formatInteger(data.output_tokens)}</dd>
    </div>
    <div>
      <dt>Capture</dt>
      <dd>
        {#if data.local_payload_available}
          <StatusBadge
            tone="success"
            label="Locally retained"
            title="A redacted payload copy is retained locally in PostgreSQL"
          />
          <small>
            Redacted copy available{data.local_payload_expires_at
              ? ` until ${formatDate(data.local_payload_expires_at)}`
              : ''}.
          </small>
        {:else if data.local_payload_expires_at}
          <StatusBadge
            tone="warning"
            label="Local retention expired"
            title="The locally retained redacted payload has expired and is no longer readable"
          />
          <small>Expired {formatDate(data.local_payload_expires_at)}.</small>
        {:else if data.payload_captured}
          <StatusBadge label="Capture queued" title="Queued for capture, so delivery is not guaranteed" />
          <small>Queued for external sink; check audit log for delivery.</small>
        {:else}
          Not captured
        {/if}
      </dd>
    </div>
    <div>
      <dt>Usage completeness</dt>
      <dd>
        <StatusBadge
          tone={data.usage_complete === true ? 'success' : data.usage_complete === false ? 'warning' : 'neutral'}
          label={data.usage_complete == null ? 'Unknown' : data.usage_complete ? 'Complete' : 'Incomplete'}
        />
      </dd>
    </div>
    {#if data.attribution?.session}
      <div>
        <dt>Session</dt>
        <dd>
          <a href={resolve(`requests?session_id=${encodeURIComponent(data.attribution.session)}`)} class="mono">
            {data.attribution.session}
          </a>
        </dd>
      </div>
    {/if}
    <div>
      <dt>Started</dt>
      <dd>{formatDate(data.started_at)}</dd>
    </div>
    <div>
      <dt>Completed</dt>
      <dd>
        {data.completed_at ? formatDate(data.completed_at) : 'Still in flight'}
      </dd>
    </div>
  </dl>
  {#if data.guardrail_decisions?.length}
    <div class="policy-decisions">
      <h3>Guardrail decisions</h3>
      <ul>
        {#each data.guardrail_decisions as decision (`${decision.guardrail_id}-${decision.revision}-${decision.phase}-${decision.outcome}`)}
          <li>
            <EntityLink
              kind="guardrail"
              id={decision.guardrail_id}
              mono
              copy
              copyAriaLabel={`Copy guardrail ID ${decision.guardrail_id}`}
            /> · {stateTitle(decision.phase)} ·
            {stateTitle(decision.action)} · {stateTitle(decision.outcome)} ·
            {decision.latency_ms} ms
            {#if decision.categories?.length}<small>
                {decision.categories.join(', ')}
              </small>{/if}
          </li>
        {/each}
      </ul>
    </div>
  {/if}
  {#if data.feedback?.length}
    <div class="policy-decisions">
      <h3>Feedback</h3>
      <ul>
        {#each data.feedback as entry (entry.id)}
          <li>
            <StatusBadge
              tone={entry.value > 0 ? 'success' : entry.value < 0 ? 'danger' : 'neutral'}
              label={entry.value > 0 ? `+${entry.value}` : `${entry.value}`}
            />
            · weight {entry.weight} · {entry.source} · {formatDate(entry.created_at)}
          </li>
        {/each}
      </ul>
    </div>
  {/if}
</section>

<style>
  small.unpriced {
    display: block;
    margin-top: 0.3rem;
    font-size: var(--text-caption);
  }
  .metric-card a {
    overflow-wrap: anywhere;
  }
  .request-facts {
    margin-top: var(--space);
    padding: var(--pad-card);
  }
  .policy-decisions {
    margin-top: var(--pad-card);
    padding-top: var(--space);
    border-top: 1px solid var(--border-hairline);
  }
  .policy-decisions li {
    margin-top: var(--space-tight);
    overflow-wrap: anywhere;
  }
  .policy-decisions small {
    display: block;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  dl {
    grid-template-columns: repeat(4, minmax(0, 1fr));
    margin-top: var(--space);
  }
  dl div {
    min-width: 0;
  }
  dt {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  dd {
    overflow-wrap: anywhere;
    margin-top: 0.25rem;
  }
  dd a {
    text-decoration: underline;
    text-underline-offset: 0.15em;
  }
  dd small {
    display: block;
    color: var(--foreground-muted);
  }
  .id-meta {
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-tight);
    margin-top: 0.2rem;
    font-size: var(--text-caption);
  }
  .id-meta a {
    display: inline-flex;
    align-items: center;
    min-width: var(--target-min);
    min-height: var(--target-min);
  }
  @media (max-width: 64rem) {
    dl {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
  }
  @media (max-width: 40rem) {
    dl {
      grid-template-columns: 1fr;
    }
  }
</style>
