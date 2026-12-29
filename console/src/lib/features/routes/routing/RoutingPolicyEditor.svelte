<script lang="ts">
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';

  import { untrack } from 'svelte';
  import { guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
  import { parseJson, parseJsonObject } from '#lib/editing/json.js';
  import RoutingPreferencesForm from './RoutingPreferencesForm.svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import type { components } from '#lib/management/schema.js';
  import { apiClient } from '#lib/session/client.js';
  import { errorMessage, mutationHeaders, unwrap } from '#lib/management/http.js';
  import { routeKeys } from '#lib/domain/routes/api.js';

  type Policy = components['schemas']['RoutingPolicy'];
  type RoutingStrategy = components['schemas']['RoutingStrategy'];
  type RoutingPolicyResource = components['schemas']['PolicyResponse'];
  type Scope = 'installation' | 'route-draft' | 'api-key';

  const ROUTING_STRATEGIES: readonly { value: RoutingStrategy; label: string }[] = [
    { value: 'weighted', label: 'Weighted' },
    { value: 'price', label: 'Price' },
    { value: 'latency', label: 'Latency' },
    { value: 'throughput', label: 'Throughput' },
    { value: 'capacity', label: 'Capacity headroom' },
    { value: 'bounded_cost', label: 'Bounded cost' }
  ];

  const POLICY_TEMPLATE = JSON.stringify(
    {
      allowed_strategies: ['weighted', 'latency'],
      constraints: {},
      defaults: { strategy: 'latency', allow_fallbacks: true }
    },
    null,
    2
  );

  async function getRoutingPolicy(scope: Scope, id: string, signal?: AbortSignal): Promise<RoutingPolicyResource> {
    return unwrap(
      await apiClient.GET('/api/v1/routing-policies/{scope}/{id}', { params: { path: { scope, id } }, signal })
    );
  }

  async function replaceRoutingPolicy(
    scope: Scope,
    id: string,
    etag: string,
    body: Policy,
    requestId: string
  ): Promise<RoutingPolicyResource> {
    return unwrap(
      await apiClient.PUT('/api/v1/routing-policies/{scope}/{id}', {
        params: { path: { scope, id }, header: mutationHeaders(etag, requestId) },
        body
      })
    );
  }
  let {
    scope,
    id,
    resourceEtag = '',
    canManage,
    disabled = false,
    embedded = false,
    dirty = $bindable(false),
    busy = $bindable(false),
    onSaved = () => {}
  }: {
    scope: Scope;
    id: string;
    resourceEtag?: string;
    canManage: boolean;
    disabled?: boolean;
    embedded?: boolean;
    dirty?: boolean;
    busy?: boolean;
    onSaved?: (etag: string, previousEtag: string) => void | Promise<void>;
  } = $props();
  let text = $state('{}');
  let staged = $state(false);
  let baseline = $state('');
  let conflict = $state(false);
  let loadedResource = $state('');
  let sections = $state({ constraints: '{}', defaults: '{}' });
  let constraintsOpen = $state(false);
  let form = $state<HTMLElement>();
  const saveMutation = useMutation();
  let actionSerial = 0;
  let editSerial = 0;
  const captureLifetime = usePrincipalLifetime(() => {
    actionSerial += 1;
    staged = false;
    conflict = false;
  });
  const policyInvalid = $derived(parseJsonObject(text) === null);
  const invalidSections = $derived(Object.values(sections).some((value) => parseJsonObject(value) === null));
  const constraintCount = $derived.by(() => {
    const parsed = parseJsonObject(sections.constraints);
    return parsed ? Object.keys(parsed).length : 0;
  });
  const hasConstraints = $derived(constraintCount > 0);
  guardUnsavedChanges(() => dirty);
  const policy = createQuery(() => ({
    queryKey: routeKeys.policy(scope, id, resourceEtag),
    queryFn: async ({ queryKey, signal }) => {
      const [, keyScope, keyId] = queryKey;
      return getRoutingPolicy(keyScope, keyId, signal);
    }
  }));
  $effect(() => {
    const resource = `${scope}:${id}`;
    if (resource === loadedResource) return;
    untrack(() => {
      // The binding moved to another resource: retire in-flight actions and
      // clear every field the previous resource owned. The new resource's own
      // values land when its policy data hydrates.
      actionSerial += 1;
      busy = false;
      text = '{}';
      baseline = '';
      sections = { constraints: '{}', defaults: '{}' };
      constraintsOpen = false;
      dirty = false;
      saveMutation.reset();
      staged = false;
      conflict = false;
    });
  });
  $effect(() => {
    const data = policy.data;
    const resource = `${scope}:${id}`;
    if (!data) return;
    untrack(() => {
      const remote = JSON.stringify(data.policy, null, 2);
      if (resource !== loadedResource || !dirty) {
        text = remote;
        syncSections();
        baseline = remote;
        dirty = false;
        conflict = false;
        loadedResource = resource;
      } else {
        conflict = remote !== baseline;
      }
    });
  });
  async function reload() {
    const resource = `${scope}:${id}`;
    const action = ++actionSerial;
    const alive = captureLifetime();
    const response = await policy.refetch();
    if (!alive() || action !== actionSerial || resource !== `${scope}:${id}`) return;
    if (!response.data || response.error) return;
    text = JSON.stringify(response.data.policy, null, 2);
    syncSections();
    baseline = text;
    dirty = false;
    conflict = false;
    saveMutation.dismiss();
  }
  $effect(() => {
    if (hasConstraints) {
      constraintsOpen = true;
    }
  });
  const current = $derived((parseJsonObject(text) ?? {}) as Partial<Policy>);
  const allowedStrategies = $derived(
    Array.isArray(current.allowed_strategies)
      ? current.allowed_strategies.filter((item): item is RoutingStrategy => typeof item === 'string')
      : []
  );
  function syncSections() {
    sections = {
      constraints: JSON.stringify(current.constraints ?? {}),
      defaults: JSON.stringify(current.defaults ?? {})
    };
  }
  function toggleAllowedStrategy(strategy: RoutingStrategy, checked: boolean) {
    const base = parseJsonObject(text);
    if (!base) {
      saveMutation.check(formProblem('Correct the policy JSON before changing fields.'));
      return;
    }
    const existing = Array.isArray(base.allowed_strategies)
      ? base.allowed_strategies.filter((item): item is RoutingStrategy => typeof item === 'string')
      : [];
    const nextValues = checked
      ? existing.includes(strategy)
        ? existing
        : [...existing, strategy]
      : existing.filter((item) => item !== strategy);
    const ordered = ROUTING_STRATEGIES.map((item) => item.value).filter((item) => nextValues.includes(item));
    const nextPolicy = { ...base, allowed_strategies: ordered.length > 0 ? ordered : null };
    text = JSON.stringify(nextPolicy, null, 2);
    dirty = true;
    editSerial += 1;
    staged = false;
    saveMutation.dismiss();
  }
  function section(key: 'constraints' | 'defaults', value: string) {
    sections[key] = value;
    dirty = true;
    editSerial += 1;
    staged = false;
    const base = parseJsonObject(text);
    const sectionValue = parseJson(value);
    if (base && sectionValue.ok) {
      text = JSON.stringify({ ...base, [key]: sectionValue.value }, null, 2);
      saveMutation.dismiss();
    } else {
      saveMutation.check(formProblem('Correct the policy JSON before changing fields.'));
    }
  }
  export function validate(): boolean {
    if (conflict) {
      saveMutation.check(formProblem('Reload the latest saved routing policy before saving.'));
      return false;
    }
    if (invalidSections) {
      saveMutation.check(formProblem('Enter valid JSON objects in both preference sections before saving.'));
      return false;
    }
    if (parseJsonObject(text) === null) {
      saveMutation.check(formProblem('Enter a valid routing policy.'));
      return false;
    }
    return true;
  }

  export async function save(options?: {
    etag?: string;
    silent?: boolean;
  }): Promise<{ ok: boolean; etag?: string; error?: string }> {
    if (!canManage || !policy.data || conflict || busy || policy.isFetching || invalidSections) {
      const error = conflict
        ? 'Reload the latest saved routing policy before saving.'
        : invalidSections
          ? 'Enter valid JSON objects in both preference sections before saving.'
          : 'Routing policy is not ready to save.';
      return { ok: false, error };
    }
    const parsed = parseJsonObject(text);
    if (!parsed) {
      saveMutation.check(formProblem('Enter a valid routing policy.'));
      if (form) await focusFormError(form);
      return { ok: false, error: 'Enter a valid routing policy.' };
    }
    const body = parsed as Policy;
    const actionScope = scope;
    const actionId = id;
    const resource = `${actionScope}:${actionId}`;
    const action = ++actionSerial;
    const submittedEdit = editSerial;
    const alive = captureLifetime();
    const isCurrent = () => alive() && action === actionSerial && resource === `${scope}:${id}`;
    busy = true;
    staged = false;
    const previousEtag = options?.etag ?? policy.data.etag;
    let savedEtag: string | undefined;
    const accepted = await saveMutation.submit(
      [actionScope, actionId, previousEtag, body] as const,
      (input, requestId) => replaceRoutingPolicy(...input, requestId),
      async (saved, current) => {
        if (!isCurrent() || !current()) return;
        savedEtag = saved.etag;
        dirty = editSerial !== submittedEdit;
        baseline = JSON.stringify(saved.policy, null, 2);
        await onSaved(saved.etag, previousEtag);
        if (!isCurrent()) return;
        if (!options?.silent) {
          await policy.refetch();
          if (!isCurrent()) return;
          if (actionScope === 'route-draft') staged = true;
          else notify('Routing policy published.');
        }
      },
      { failure: (e) => errorMessage(e, 'Enter a valid routing policy.') }
    );
    if (isCurrent()) busy = false;
    if (accepted && isCurrent() && !dirty) {
      return { ok: true, etag: savedEtag };
    }
    return { ok: false, error: saveMutation.error || 'Routing policy could not be saved.' };
  }

  function handleSubmit(event: SubmitEvent) {
    event.preventDefault();
    void save();
  }
</script>

{#snippet editorBody()}
  <QueryError query={policy} message="Policy could not be loaded." />
  <FormErrorSummary message={saveMutation.error} />
  {#if invalidSections}
    <FormErrorSummary message="Enter valid JSON objects in both preference sections before saving." />
  {/if}
  {#if conflict || saveMutation.error || invalidSections}<Callout tone="warning">
      Your input is preserved. Reload to use the latest saved policy.
      {#snippet actions()}
        <Button small busy={policy.isFetching} disabled={busy || disabled} onclick={reload}>Reload policy</Button>
      {/snippet}
    </Callout>{/if}
  {#if staged}<Callout tone="success">Routing policy staged. Activate the route to apply it.</Callout>{/if}
  {#if policy.data}
    {#snippet policyFieldset()}
      <fieldset disabled={!canManage || disabled || busy || policy.isFetching}>
        <legend class="sr-only">Policy</legend>
        <RoutingPreferencesForm
          bind:value={sections.defaults}
          id="policy-defaults-{scope}-{id}"
          showJsonEditor={false}
          disabled={!canManage || disabled || busy}
          onChange={(value) => section('defaults', value)}
        />
        <Advanced label="Required constraints" open={constraintsOpen}>
          {#snippet badge()}
            <span class="disclosure-meta">
              {hasConstraints
                ? `(${constraintCount} ${constraintCount === 1 ? 'rule' : 'rules'} configured)`
                : '(No rules configured)'}
            </span>
          {/snippet}
          <RoutingPreferencesForm
            bind:value={sections.constraints}
            id="policy-constraints-{scope}-{id}"
            constraintsOnly
            showJsonEditor={false}
            disabled={!canManage || disabled || busy}
            onChange={(value) => section('constraints', value)}
          />
        </Advanced>
        <fieldset class="permitted-strategies" disabled={!canManage || disabled || busy || policy.isFetching}>
          <legend>Permitted strategies</legend>
          <p class="section-help">Leave all unchecked to allow every routing strategy.</p>
          {#if policyInvalid}
            <p class="section-help">Fix the JSON in Edit policy as JSON to resume editing fields here.</p>
          {:else}
            <div class="strategy-checks">
              {#each ROUTING_STRATEGIES as strategy (strategy.value)}
                <CheckField
                  label={strategy.label}
                  checked={allowedStrategies.includes(strategy.value)}
                  onchange={(event) => toggleAllowedStrategy(strategy.value, event.currentTarget.checked)}
                />
              {/each}
            </div>
          {/if}
        </fieldset>
        <Advanced defer={false} label="Edit policy as JSON" open={policyInvalid}>
          <JsonField
            label="Policy configuration"
            rootType="object"
            rows={16}
            template={POLICY_TEMPLATE}
            disabled={!canManage || disabled || busy || policy.isFetching}
            bind:value={text}
            onValueChange={(next) => {
              text = next;
              dirty = true;
              editSerial += 1;
              staged = false;
              if (parseJsonObject(next) !== null) {
                syncSections();
                saveMutation.dismiss();
              }
            }}
          />
        </Advanced>
      </fieldset>
    {/snippet}
    {#if embedded}
      <div class="routing-fields" bind:this={form}>
        {@render policyFieldset()}
      </div>
    {:else}
      <form novalidate bind:this={form} onsubmit={handleSubmit}>
        {@render policyFieldset()}
        {#if canManage}<div class="form-actions is-sticky">
            <Button
              type="submit"
              variant={scope === 'route-draft' ? 'secondary' : 'primary'}
              {busy}
              disabled={disabled || policy.isFetching || conflict || invalidSections}
            >
              {busy ? 'Saving…' : 'Save routing policy'}
            </Button>
          </div>{/if}
      </form>
    {/if}
  {:else if policy.isPending}
    <Skeleton label="Loading routing policy…" />
  {/if}
{/snippet}

{#if embedded}
  <div class="routing-embedded" data-routing-policy-editor>
    {@render editorBody()}
  </div>
{:else}
  <section class="card stack-card">
    <h2>Provider routing policy</h2>
    {@render editorBody()}
  </section>
{/if}

<style>
  fieldset {
    display: grid;
    gap: var(--space-section);
  }

  .permitted-strategies {
    display: grid;
    gap: 0.5rem;
  }

  .permitted-strategies legend {
    font-weight: 600;
  }

  .strategy-checks {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem 1.25rem;
  }

  .disclosure-meta {
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
    font-weight: 400;
  }
</style>
