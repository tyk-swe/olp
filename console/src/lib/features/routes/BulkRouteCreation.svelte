<script lang="ts">
  import {
    useMutationIntents,
    usePrincipalLifetime
  } from '#lib/editing/mutationIntent.svelte.js';
  import { useAction } from '#lib/editing/action.svelte.js';

  import { resolve } from '$app/paths';
  import {
    createRouteDraft,
    activateRoute,
    type RouteDraftValidation
  } from './api.js';
  import { fidelityOptions, type FidelityMode } from './routeFidelity.js';
  import type { ProviderModelInventory } from '#lib/features/providers/models.js';
  import { errorMessage, isEtagMismatch } from '#lib/management/http.js';

  const activateRouteIntent = useMutationIntents();
  const createIntents = useMutationIntents();
  const createAction = useAction();
  const publishAction = useAction();
  let {
    models,
    canManage,
    outdated = false
  }: {
    models: ProviderModelInventory[];
    canManage: boolean;
    outdated?: boolean;
  } = $props();
  let chosen = $state<Array<{ entry: ProviderModelInventory; slug: string }>>(
    []
  );
  // Choices reference the displayed rows; a replacement page swaps in new
  // entry objects, so anything pointing at rows the page no longer shows is
  // dropped instead of creating routes from superseded data.
  $effect(() => {
    const shown = new Set(models.map((entry) => entry.model.id));
    const kept = chosen.filter((item) => shown.has(item.entry.model.id));
    if (kept.length !== chosen.length) chosen = kept;
  });
  // Like every route, bulk drafts are strict unless the author declares them
  // transformed; nothing is chosen on the author's behalf.
  let fidelity = $state<FidelityMode>('strict');
  let busy = $state(false);
  let cancelled = $state(false);
  let published = $state<string[]>([]);
  let errors = $state<string[]>([]);
  let created = $state<RouteDraftValidation[]>([]);
  const captureLifetime = usePrincipalLifetime(() => {
    cancelled = true;
    busy = false;
    chosen = [];
    created = [];
    published = [];
    errors = [];
    createIntents.reset();
    activateRouteIntent.reset();
  });
  function choose(entry: ProviderModelInventory, checked: boolean) {
    if (!checked) {
      chosen = chosen.filter((item) => item.entry.model.id !== entry.model.id);
      return;
    }
    const name = entry.metadata?.canonical_model || entry.model.upstream_model;
    const base = name
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, '-')
      .slice(0, entry.metadata?.canonical_model ? 63 : 54)
      .replace(/^-|-$/g, '');
    const slug = entry.metadata?.canonical_model
      ? base
      : `${base}-${entry.provider_id.slice(-8)}`;
    chosen = [...chosen, { entry, slug }];
  }
  async function create(event: SubmitEvent) {
    event.preventDefault();
    if (busy || !canManage || outdated) return;
    const active = captureLifetime();
    const isCurrent = () => active() && !cancelled;
    busy = true;
    cancelled = false;
    errors = [];
    const groups = Map.groupBy(chosen, (item) => item.slug);
    for (const [slug, items] of groups) {
      if (!isCurrent()) break;
      if (created.some((item) => item.slug === slug)) continue;
      const operations = [
        ...new Set(
          items[0].entry.model.capabilities.map(
            (capability) => capability.operation
          )
        )
      ].filter((operation) =>
        items.every((item) =>
          item.entry.model.capabilities.some(
            (capability) =>
              capability.operation === operation &&
              capability.source === 'certified'
          )
        )
      );
      if (!operations.length) {
        errors = [
          ...errors,
          `${slug}: select models sharing a certified operation.`
        ];
        continue;
      }
      const input: Parameters<typeof createRouteDraft>[0] = {
        slug,
        operations,
        overall_timeout_ms: 120000,
        max_attempts: Math.min(items.length, 32767),
        fidelity: { mode: fidelity },
        targets: items.map(({ entry }) => ({
          provider_id: entry.provider_id,
          provider_model: entry.model.upstream_model,
          priority: 0,
          weight: 1,
          timeout_ms: 60000
        }))
      };
      await createAction.run(
        () =>
          createIntents.submit(slug, input, (payload, requestId) =>
            createRouteDraft(payload, requestId)
          ),
        (draft) => {
          if (isCurrent()) created = [...created, draft];
        },
        {
          key: slug,
          failure: (e) => {
            if (!isCurrent()) return '';
            errors = [...errors, `${slug}: ${errorMessage(e)}`];
            return errorMessage(e);
          }
        }
      );
    }
    if (active()) busy = false;
  }
  async function publish() {
    if (busy || !canManage || outdated) return;
    const active = captureLifetime();
    const isCurrent = () => active() && !cancelled;
    busy = true;
    cancelled = false;
    errors = [];
    for (const route of created) {
      if (!isCurrent()) break;
      if (published.includes(route.id)) continue;
      const snap = { id: route.id, etag: route.etag };
      await publishAction.run(
        () =>
          activateRouteIntent.submit(
            'activateRoute' + ':' + route.id,
            snap,
            (input, requestId) => activateRoute(input, requestId)
          ),
        () => {
          if (isCurrent()) published = [...published, route.id];
        },
        {
          key: route.id,
          failure: (error) => {
            if (!isCurrent()) return '';
            const message = isEtagMismatch(error)
              ? 'This draft changed. Open it to review and publish the current version.'
              : errorMessage(error);
            errors = [...errors, `${route.slug}: ${message}`];
            return errorMessage(error);
          }
        }
      );
    }
    if (active()) busy = false;
  }
</script>

{#if canManage}
  <details class="card bulk-routes">
    <summary>Compare models and create routes</summary>
    <div class="body">
      <p class="section-help">
        Select activated models, then review route names. Assign the same route
        name to multiple models to create a route with multiple provider
        targets.
      </p>
      <div class="choices">
        {#each models as entry (entry.model.id)}<label class="check-field">
            <input
              type="checkbox"
              checked={chosen.some(
                (item) => item.entry.model.id === entry.model.id
              )}
              disabled={busy ||
                outdated ||
                !entry.model.enabled ||
                !entry.available}
              onchange={(event) => choose(entry, event.currentTarget.checked)}
            /><span>
              {entry.provider_name} · {entry.model.display_name}<small>
                {entry.available ? 'Published' : 'Activate connection first'} · Context:
                {entry.metadata?.context_length ?? 'Unknown'} · Region: {entry
                  .metadata?.region ?? 'Unknown'} · Output limit: {entry
                  .metadata?.max_output_tokens ?? 'Unknown'} · Quantization: {entry
                  .metadata?.quantization ?? 'Unknown'} · Zero retention: {entry
                  .metadata?.zero_data_retention == null
                  ? 'Unknown'
                  : entry.metadata.zero_data_retention
                    ? 'Yes'
                    : 'No'}
              </small>
            </span>
          </label>{/each}
      </div>
      {#if chosen.length}<form onsubmit={create}>
          {#each chosen as item (item.entry.model.id)}<label class="route-name">
              {item.entry.provider_name} · {item.entry.model
                .upstream_model}<input
                bind:value={item.slug}
                pattern="[a-z0-9]+(-[a-z0-9]+)*"
                maxlength="63"
                required
                aria-label="Route name for {item.entry.provider_name} {item
                  .entry.model.upstream_model}"
              />
            </label>{/each}
          <div class="form-field">
            <label for="bulk-route-fidelity">Route fidelity</label>
            <select
              id="bulk-route-fidelity"
              bind:value={fidelity}
              disabled={busy}
              aria-describedby="bulk-route-fidelity-help"
            >
              {#each fidelityOptions as option (option.value)}<option
                  value={option.value}
                >
                  {option.label}
                </option>{/each}
            </select>
            <small id="bulk-route-fidelity-help">
              Applies to every draft created here. Strict targets require
              versioned provider profiles; declare the routes transformed to use
              Automatic providers or translate between dialects.
            </small>
          </div>
          <div class="form-actions">
            <button
              class={[
                'button',
                created.length ? 'button-secondary' : 'button-primary'
              ]}
              disabled={busy}
              aria-busy={busy || undefined}
            >
              {busy ? 'Creating…' : 'Create reviewed route drafts'}
            </button>
          </div>
        </form>{/if}
      {#if busy}<button
          class="button button-secondary"
          type="button"
          disabled={cancelled}
          onclick={() => {
            cancelled = true;
          }}
        >
          {cancelled ? 'Stopping…' : 'Stop after current route'}
        </button>{/if}
      {#if errors.length}<ul class="inline-problem" role="alert">
          {#each errors as error (error)}<li>{error}</li>{/each}
        </ul>{/if}
      {#if created.length}<p>
          Review the created drafts, then publish them. Each draft is validated
          during publication.
        </p>
        <ul>
          {#each created as route (route.id)}
            <li>
              <a href={resolve(`routes/${route.id}`)}>{route.slug}</a>
              {published.includes(route.id) ? 'Published' : 'Draft'}
            </li>{/each}
        </ul>
        <button
          class="button button-primary"
          type="button"
          disabled={busy || published.length === created.length}
          aria-busy={busy || undefined}
          onclick={publish}
        >
          Validate and publish reviewed routes
        </button>{/if}
    </div>
  </details>
{/if}

<style>
  .bulk-routes {
    margin-top: var(--space);
    padding: var(--pad-card);
  }
  .body {
    display: grid;
    margin-top: var(--space);
    gap: var(--space);
    justify-items: start;
  }
  summary {
    font-weight: 500;
    cursor: pointer;
  }
  .choices,
  form {
    display: grid;
    justify-self: stretch;
    gap: 0.75rem;
  }
  .choices {
    max-height: 18rem;
    overflow: auto;
  }
  .choices small {
    display: block;
    color: var(--foreground-muted);
    font-size: var(--text-control-sm);
  }
  .route-name {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: var(--space);
    align-items: center;
  }
  .inline-problem {
    justify-self: stretch;
  }
  @media (max-width: 40rem) {
    .route-name {
      grid-template-columns: 1fr;
    }
  }
</style>
