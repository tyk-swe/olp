<script lang="ts">
  import { untrack } from 'svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import { resolve } from '$app/paths';
  import { getProvider } from '#lib/domain/providers/api.js';
  import { providerKeys } from '#lib/domain/providers/providerKeys.js';
  import {
    saveCodeAccount,
    type CodeAccount,
    type CodeAccountWrite
  } from '#lib/features/code-mode/api.js';

  import {
    extraUsageAdapterFor,
    providerProfilePending,
    showsExtraUsage
  } from './presentation';

  import AccountEnrollment from './AccountEnrollment.svelte';
  import { validateAccount, type ResourceEditorProps } from './drafts';
  import ResourceEditorForm from './ResourceEditorForm.svelte';
  import { providerQueries } from '#lib/domain/providers/queries.js';

  let {
    current,
    projectId,
    allowed,
    onDraftChange,
    onSaved,
    onCancel
  }: ResourceEditorProps<CodeAccount> = $props();
  const initial = untrack(() => current);
  let name = $state(initial?.name ?? '');
  let providerId = $state(initial?.provider_id ?? '');
  let credentialId = $state(initial?.credential_id ?? '');
  let models = $state(initial?.models.join('\n') ?? '');
  let cycleAnchor = $state(initial?.cycle_anchor ?? '');
  let maxConcurrency = $state(initial?.max_concurrency ?? undefined);
  let enabled = $state(initial?.enabled ?? true);
  let extraUsage = $state(
    initial?.extra_usage_enabled == null
      ? ''
      : String(initial.extra_usage_enabled)
  );
  let enrolling = $state(false);

  const providers = createQuery(providerQueries.all);
  const credentials = createQuery(() => ({
    ...providerQueries.credentials(providerId),
    enabled: !!providerId
  }));
  const provider = createQuery(() => ({
    queryKey: providerKeys.detail(providerId),
    queryFn: ({ signal }) => getProvider(providerId, signal),
    enabled: !!providerId
  }));
  const profilePending = $derived(
    providerProfilePending(!initial, providerId, provider.data !== undefined)
  );
  const extraUsageAdapter = $derived(
    extraUsageAdapterFor(
      initial?.adapter,
      !initial,
      provider.data?.configuration.profile_id
    )
  );
  const qwenTokenPlan = $derived(
    initial?.adapter === 'qwen_token_plan' ||
      provider.data?.configuration.profile_id === 'qwen-token-plan' ||
      provider.data?.configuration.profile_id === 'qwen-token-plan-cn'
  );
  function validate() {
    return validateAccount({
      projectId,
      name,
      providerId,
      credentialId,
      models,
      qwenTokenPlan,
      cycleAnchor,
      maxConcurrency,
      enabled,
      extraUsageAdapter,
      extraUsage,
      recordedExtraUsage: initial?.extra_usage_enabled
    });
  }

  function persist(input: CodeAccountWrite, requestId: string) {
    return saveCodeAccount(
      current
        ? { kind: 'update', body: input, current }
        : { kind: 'create', body: input, requestId }
    );
  }
</script>

{#snippet enrollment({
  locked,
  markDirty
}: {
  locked: boolean;
  markDirty: () => void;
})}
  {#if providerId}
    {#key providerId}
      <AccountEnrollment
        {providerId}
        allowed={allowed && !locked}
        onComplete={(id) => {
          credentialId = id;
          markDirty();
        }}
        onBusyChange={(value) => (enrolling = value)}
      />
    {/key}
  {/if}
{/snippet}

<ResourceEditorForm
  title="account"
  creating={!current}
  {allowed}
  {validate}
  {persist}
  {onDraftChange}
  {onSaved}
  {onCancel}
  referenceError={providers.error || credentials.error || provider.error}
  {enrolling}
  saveBlocked={profilePending}
  {enrollment}
>
  <div class="form-field">
    <label for="code-name">Name</label>
    <input id="code-name" bind:value={name} required maxlength="100" />
  </div>
  <div class="form-field">
    <label for="code-provider">Provider</label>
    <select
      id="code-provider"
      bind:value={providerId}
      disabled={!!current || enrolling}
      required
      onchange={() => (credentialId = '')}
    >
      <option value="">Choose a provider</option>
      {#each (providers.data ?? []).filter((p) => p.project_id === projectId) as provider (provider.id)}<option
          value={provider.id}
        >
          {provider.name}
        </option>{/each}
      {#if providerId && !providers.data?.some((p) => p.id === providerId && p.project_id === projectId)}
        <option value={providerId}>{providerId} · current selection</option>
      {/if}
    </select>
    <small>
      <a href={resolve('providers')}>
        Manage providers and grant authentication
      </a>. Code mode needs no inference probe or provider activation.
    </small>
  </div>
  <div class="form-field">
    <label for="code-credential">Enrolled credential version</label>
    <select
      id="code-credential"
      bind:value={credentialId}
      required
      disabled={enrolling}
    >
      <option value="">Choose an enrolled grant</option>
      {#each (credentials.data ?? []).filter((c) => c.grant) as credential (credential.id)}
        <option value={credential.id}>
          Version {credential.version} · {credential.grant?.principal}
          {credential.revoked_at ? '· revoked' : ''}
        </option>
      {/each}
      {#if credentialId && !credentials.data?.some((c) => c.id === credentialId)}<option
          value={credentialId}
        >
          {credentialId} · current selection
        </option>{/if}
    </select>
    <small>
      Replacing a credential must preserve the observed principal. Existing
      trees never switch accounts.
    </small>
  </div>
  <div class="form-field">
    <label for="code-models">Native models</label>
    <textarea
      id="code-models"
      bind:value={models}
      required
      rows="3"
      placeholder="One native model identifier per line"></textarea>
    <small>
      Model names pass through unchanged. An allowed model is not proof of
      client or inference qualification.
    </small>
  </div>
  <div class="form-field">
    <label for="code-max-concurrency">Maximum simultaneous generations</label>
    <input
      id="code-max-concurrency"
      type="number"
      min="1"
      max="2147483647"
      step="1"
      bind:value={maxConcurrency}
    />
    <small>
      Leave blank for no account limit. The limit is shared across routes and
      keys.
    </small>
  </div>
  {#if qwenTokenPlan}
    <div class="form-field">
      <label for="code-cycle-anchor">Subscription cycle anchor</label>
      <input id="code-cycle-anchor" type="date" bind:value={cycleAnchor} />
      <small>
        Optional. The monthly quota reset is reported as the next monthly
        anniversary of this date. Without an anchor no reset is reported.
      </small>
    </div>
  {/if}
  <label class="check-field">
    <input type="checkbox" bind:checked={enabled} />Enabled
  </label>
  {#if showsExtraUsage(extraUsageAdapter)}
    <div class="form-field">
      <label for="code-extra-usage">Extra Usage</label>
      <select id="code-extra-usage" bind:value={extraUsage}>
        <option value="">Not recorded</option>
        <option value="true">On</option>
        <option value="false">Off</option>
      </select>
      <small>
        Extra Usage is a paid fallback beyond the plan quota. Record the member
        setting for this Kimi account so paid use is never read as spare
        included allowance.
      </small>
    </div>
  {/if}
</ResourceEditorForm>
