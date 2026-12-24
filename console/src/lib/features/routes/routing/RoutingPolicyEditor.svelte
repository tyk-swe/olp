<script lang="ts">
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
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
  type RoutingPolicyResource = components['schemas']['PolicyResponse'];
  type Scope = 'installation' | 'route-draft' | 'api-key';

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
    dirty = $bindable(false),
    busy = $bindable(false),
    onSaved = () => {}
  }: {
    scope: Scope;
    id: string;
    resourceEtag?: string;
    canManage: boolean;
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
  const saveMutation = useMutation();
  let actionSerial = 0;
  let editSerial = 0;
  const captureLifetime = usePrincipalLifetime(() => {
    actionSerial += 1;
    staged = false;
    conflict = false;
  });
  const invalidSections = $derived(Object.values(sections).some((value) => parseJsonObject(value) === null));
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
  const current = $derived((parseJsonObject(text) ?? {}) as Partial<Policy>);
  function syncSections() {
    sections = {
      constraints: JSON.stringify(current.constraints ?? {}),
      defaults: JSON.stringify(current.defaults ?? {})
    };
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
  export async function save(event?: SubmitEvent) {
    event?.preventDefault();
    if (!canManage || !policy.data || conflict || busy || policy.isFetching || invalidSections) return;
    const parsed = parseJsonObject(text);
    if (!parsed) {
      saveMutation.check(formProblem('Enter a valid routing policy.'));
      return;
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
    const previousEtag = policy.data.etag;
    const accepted = await saveMutation.submit(
      [actionScope, actionId, previousEtag, body] as const,
      (input, requestId) => replaceRoutingPolicy(...input, requestId),
      async (saved, current) => {
        if (!isCurrent() || !current()) return;
        dirty = editSerial !== submittedEdit;
        baseline = JSON.stringify(saved.policy, null, 2);
        await onSaved(saved.etag, previousEtag);
        if (!isCurrent()) return;
        await policy.refetch();
        if (!isCurrent()) return;
        if (actionScope === 'route-draft') staged = true;
        else notify('Routing policy published.');
      },
      { failure: (e) => errorMessage(e, 'Enter a valid routing policy.') }
    );
    if (isCurrent()) busy = false;
    return accepted && isCurrent() && !dirty;
  }
</script>

<section class="card stack-card">
  <h2>Provider routing policy</h2>
  <QueryError query={policy} message="Policy could not be loaded." />
  <FormErrorSummary message={saveMutation.error} />
  {#if invalidSections}<p class="inline-problem" role="alert">
      Enter valid JSON objects in both preference sections before saving.
    </p>{/if}
  {#if conflict || saveMutation.error || invalidSections}<Callout tone="warning">
      Your input is preserved. Reload to use the latest saved policy.
      {#snippet actions()}
        <Button small busy={policy.isFetching} disabled={busy} onclick={reload}>Reload policy</Button>
      {/snippet}
    </Callout>{/if}
  {#if staged}<Callout tone="success">Routing policy staged. Activate the route to apply it.</Callout>{/if}
  {#if policy.data}
    <form onsubmit={save}>
      <fieldset disabled={!canManage || busy || policy.isFetching}>
        <legend class="sr-only">Policy</legend>
        <RoutingPreferencesForm
          bind:value={sections.constraints}
          id="policy-constraints-{scope}-{id}"
          constraintsOnly
          disabled={!canManage || busy}
          onChange={(value) => section('constraints', value)}
        />
        <RoutingPreferencesForm
          bind:value={sections.defaults}
          id="policy-defaults-{scope}-{id}"
          disabled={!canManage || busy}
          onChange={(value) => section('defaults', value)}
        />
        <Advanced label="Advanced policy and permitted strategies">
          <TextareaField
            label="Policy configuration"
            class="mono"
            rows={16}
            spellcheck="false"
            oninput={(event) => {
              text = event.currentTarget.value;
              dirty = true;
              editSerial += 1;
              staged = false;
              syncSections();
            }}
            bind:value={text}
          />
        </Advanced>
      </fieldset>
      {#if canManage}<div class="form-actions is-sticky">
          <Button
            type="submit"
            variant={scope === 'route-draft' ? 'secondary' : 'primary'}
            {busy}
            disabled={policy.isFetching || conflict || invalidSections}
          >
            {busy ? 'Saving…' : 'Save routing policy'}
          </Button>
        </div>{/if}
    </form>
  {:else if policy.isPending}
    <Skeleton label="Loading routing policy…" />
  {/if}
</section>

<style>
  fieldset {
    display: grid;
    gap: var(--space-section);
  }
</style>
