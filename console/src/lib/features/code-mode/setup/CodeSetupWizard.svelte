<script lang="ts">
  import { onDestroy } from 'svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import { resolve } from '$app/paths';
  import { confirmDiscardChanges } from '#lib/editing/unsavedChanges.js';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import RouteKey from './RouteKey.svelte';
  import { apiKeyQueries } from '#lib/domain/api-keys/queries.js';
  import { providerQueries } from '#lib/domain/providers/queries.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { codeKeys, type CodeClient, type CodePool, type CodeRoute } from '#lib/features/code-mode/api.js';
  import ClientConfiguration from '#lib/features/code-mode/clients/ClientConfiguration.svelte';
  import { codeQueries } from '#lib/features/code-mode/queries.svelte.js';
  import type { AccountField } from '#lib/features/code-mode/drafts.js';
  import { ownedPairedQuery } from '../runners/api.js';
  import {
    poolAccounts,
    isRunnerAccount,
    usesPairedRunner,
    subscriptionProfileMeta
  } from '#lib/features/code-mode/inventory.js';
  import { mutationError, runnerProtocol, suggestRouteSlug } from '#lib/features/code-mode/presentation.js';
  import {
    runWizardProvision,
    supportsCodeRoute,
    type KeyChoice,
    validateExistingAccount,
    validateWizardAccount,
    validateWizardStep2,
    type WizardProgress,
    type WizardSubmission
  } from './setupWizard.js';
  import SetupWizardAccountStep from './SetupWizardAccountStep.svelte';
  import SetupWizardRouteStep from './SetupWizardRouteStep.svelte';

  let {
    projectId,
    gatewayURL,
    onGatewayURLChange,
    onManual,
    onDraftChange,
    onClose
  }: {
    onManual?: () => void;
    onDraftChange?: (dirty: boolean) => void;
    projectId: string;
    gatewayURL: string;
    onGatewayURLChange: (value: string) => void;
    onClose: () => void;
  } = $props();

  const access = useRole();
  const client = useQueryClient();
  const publishAction = useMutation<AccountField>();

  let preferredClient = $state<CodeClient>();
  let creating = $state(false);
  let keyBusy = $state(false);
  let chosenKeyMode = $state<KeyChoice>();
  let step = $state<1 | 2 | 3>(1);
  let chosenAccountId = $state('');
  let providerId = $state('');
  let credentialId = $state('');
  let accountName = $state('');
  let accountModels = $state<string[]>([]);
  let plugin = $state(false);
  let activatedId = $state('');
  let enrolling = $state(false);

  let poolMode = $state<'new' | 'existing'>('new');
  let selectedPoolId = $state('');
  let poolKind = $state<CodePool['kind']>('personal');
  let chosenKeyIds = $state<string[]>();

  let progress = $state<WizardProgress>({ account: null, pool: null, route: null });
  let publishedRoute = $state<CodeRoute | null>(null);

  const busy = $derived(publishAction.busy || enrolling || creating || keyBusy);
  const dirty = $derived(step < 3 && (step === 2 || plugin || !!providerId || !!chosenAccountId || !!preferredClient));
  $effect(() => onDraftChange?.(dirty || busy));
  onDestroy(() => onDraftChange?.(false));

  const existingAccounts = createQuery(() => codeQueries.allAccounts(projectId));
  const existingPools = createQuery(() => codeQueries.allPools(projectId));
  const keys = createQuery(() => ({ ...apiKeyQueries.all(), enabled: access.allows('GET /api/v1/api-keys') }));
  const credentials = createQuery(() => ({ ...providerQueries.credentials(providerId), enabled: !!providerId }));
  const eligibleAccounts = $derived(
    (existingAccounts.data ?? []).filter((account) => account.enabled && account.runner?.billing !== 'metered')
  );
  const hasAccounts = $derived(eligibleAccounts.length > 0);
  let accountMode = $derived<'new' | 'existing'>(hasAccounts ? 'existing' : 'new');
  const selectedProvider = createQuery(() => ({
    ...providerQueries.detail(providerId),
    enabled: accountMode === 'new' && !!providerId
  }));

  const selectedAccountId = $derived(
    chosenAccountId || (accountMode === 'existing' && eligibleAccounts.length === 1 ? eligibleAccounts[0].id : '')
  );
  const selectedAccount = $derived(
    accountMode === 'existing' ? eligibleAccounts.find((item) => item.id === selectedAccountId) : undefined
  );
  $effect(() => {
    if (!activatedId || !eligibleAccounts.some((account) => account.id === activatedId)) return;
    chosenAccountId = activatedId;
    accountMode = 'existing';
    poolMode = 'new';
    plugin = false;
    enrolling = false;
    activatedId = '';
    publishAction.dismiss();
    step = 2;
  });
  const paired = $derived(selectedAccount?.runner?.placement === 'paired');
  const owned = createQuery(() => ownedPairedQuery(projectId, access.user?.id ?? '', paired));
  const canCreatePool = $derived(!paired || (!!selectedAccount && !!owned.data?.has(selectedAccount.id)));
  const reusablePools = $derived(
    selectedAccount ? (existingPools.data ?? []).filter((pool) => poolAccounts(pool, [selectedAccount]).length) : []
  );
  const selectedPool = $derived(reusablePools.find((pool) => pool.id === selectedPoolId));
  const translationProvider = $derived(
    selectedAccount?.adapter === 'antigravity' ||
      (accountMode === 'new' && selectedProvider.data?.configuration.profile_id === 'antigravity-subscription')
      ? 'Antigravity'
      : runnerProtocol(selectedAccount?.adapter) === 'gemini'
        ? 'Google Gemini'
        : null
  );
  let translationChoice = $state<boolean>();
  const profileId = $derived(selectedProvider.data?.configuration.profile_id);
  const adapter = $derived(selectedAccount?.adapter ?? subscriptionProfileMeta(profileId)?.adapter ?? '');
  const accountLabel = $derived(selectedAccount?.name ?? accountName);
  const seed = $derived(
    selectedAccount && !isRunnerAccount(selectedAccount) ? (selectedAccount.adapter ?? accountLabel) : accountLabel
  );
  let poolName = $derived(accountLabel.trim().slice(0, 100));
  const savedSlug = $derived(progress.route?.slug);
  let routeSlug = $derived(savedSlug ?? suggestRouteSlug(`${seed}-coding`));

  const projectKeys = $derived((keys.data ?? []).filter((key) => key.project_id === projectId));
  const groups = createQuery(() => ({
    ...projectQueries.routeGroups(projectId),
    enabled:
      projectKeys.some((key) => key.allowed_route_groups?.length) &&
      access.allows('GET /api/v1/projects/{project_id}/route-groups')
  }));
  const usableKeys = $derived(
    projectKeys.filter((key) => supportsCodeRoute(key, routeSlug.trim(), groups.data?.groups))
  );
  const availableKeys = $derived(
    usableKeys.filter((key) => poolKind === 'shared' || key.created_by === access.user?.id)
  );
  const canCreateKey = $derived(access.allows('POST /api/v1/api-keys'));
  const keyChoice = $derived<KeyChoice>(
    chosenKeyMode === 'later' || (chosenKeyMode === 'create' && canCreateKey)
      ? chosenKeyMode
      : availableKeys.length
        ? 'existing'
        : canCreateKey
          ? 'create'
          : 'later'
  );
  const keyIds = $derived(chosenKeyIds ?? (availableKeys.length === 1 ? [availableKeys[0].id] : []));
  const publishedPool = $derived(poolMode === 'existing' ? selectedPool : progress.pool);
  const hasKey = $derived(usableKeys.some((key) => publishedPool?.api_key_ids.includes(key.id)));
  const createKey = $derived(poolMode === 'new' && keyChoice === 'create');
  const enrolledCredentials = $derived((credentials.data ?? []).filter((item) => item.grant && !item.revoked_at));

  $effect(() => {
    if (providerId && !credentialId && enrolledCredentials.length === 1) {
      credentialId = enrolledCredentials[0].id;
    }
  });

  const assigned = $derived(poolAccounts(selectedPool, eligibleAccounts));
  const activeModels = $derived(
    accountMode === 'new'
      ? accountModels
      : poolMode === 'existing'
        ? (assigned.find((account) => account.id === selectedAccountId)?.models ?? [])
        : (selectedAccount?.models ?? [])
  );
  const usesRunner = $derived(poolMode === 'new' ? paired : usesPairedRunner(assigned, activeModels));

  function goToStep2() {
    publishAction.dismiss();
    if (accountMode === 'existing') {
      const checked = validateExistingAccount(
        selectedAccount,
        progress.pool,
        canCreatePool,
        reusablePools,
        owned.isFetching || existingPools.isFetching
      );
      if (!publishAction.check(checked)) return;
      if (paired && poolKind !== 'personal' && !progress.pool) {
        poolKind = 'personal';
        chosenKeyIds = undefined;
      }
      if (!canCreatePool && !progress.pool) poolMode = 'existing';
      if (!selectedPool) {
        selectedPoolId = reusablePools[0]?.id ?? '';
        if (!selectedPoolId) poolMode = 'new';
      }
      step = 2;
      return;
    }
    const check = validateWizardAccount({ projectId, accountName, providerId, credentialId, models: accountModels });
    if (!publishAction.check(check)) return;
    poolMode = 'new';
    step = 2;
  }

  async function createAndPublish(translation: boolean) {
    const submission: WizardSubmission = {
      projectId,
      userId: access.user?.id ?? '',
      accountMode,
      selectedAccountId,
      providerId,
      credentialId,
      accountName,
      models: activeModels,
      poolMode,
      selectedPoolId,
      poolName,
      poolKind,
      keyIds:
        poolMode === 'new' && keyChoice === 'existing'
          ? keyIds.filter((id) => availableKeys.some((key) => key.id === id))
          : [],
      routeSlug,
      translationProvider,
      translation
    };
    const checked = progress.pendingPublish
      ? { ok: true as const, value: progress.pendingPublish.plan }
      : validateWizardStep2(submission, paired && !progress.pool, canCreatePool);
    if (!publishAction.check(checked)) return;
    await publishAction.submit(
      checked.value,
      (input, requestId) =>
        runWizardProvision(input, requestId, progress, (next) => {
          progress = next;
        }),
      async (published) => {
        publishedRoute = published;
        step = 3;
        await client.invalidateQueries({ queryKey: codeKeys.root });
      },
      { failure: (cause) => mutationError(cause) }
    );
  }
</script>

<Dialog
  title="Set up a client"
  placement="side"
  size="wide"
  {busy}
  canClose={() => !busy && confirmDiscardChanges(dirty)}
  {onClose}
>
  {#snippet children(close)}
    <ol class="steps" aria-label="Setup steps">
      <li class:active={step === 1} class:done={step > 1}>
        <span>1</span> Client
      </li>
      <li class:active={step === 2} class:done={step > 2}>
        <span>2</span> Access
      </li>
      <li class:active={step === 3}><span>3</span> Connect</li>
    </ol>

    {#if step === 1}
      <SetupWizardAccountStep
        {projectId}
        bind:plugin
        onActivated={(id) => {
          enrolling = false;
          activatedId = id;
        }}
        waiting={!!activatedId}
        retryAccounts={() => existingAccounts.refetch()}
        bind:preferredClient
        bind:creating
        {onManual}
        {profileId}
        loading={accountMode === 'new' && !!providerId && selectedProvider.isPending}
        bind:accountMode
        bind:selectedAccountId={() => selectedAccountId, (id) => (chosenAccountId = id)}
        bind:providerId
        bind:credentialId
        bind:accountName
        bind:accountModels
        bind:enrolling
        {eligibleAccounts}
        {enrolledCredentials}
        error={publishAction.error || Object.values(publishAction.fieldErrors).find(Boolean) || ''}
        onContinue={goToStep2}
        onCancel={close}
      />
    {:else if step === 2}
      <SetupWizardRouteStep
        {projectId}
        accountName={accountLabel}
        {preferredClient}
        {adapter}
        models={activeModels}
        {canCreateKey}
        bind:keyChoice={() => keyChoice, (choice) => (chosenKeyMode = choice)}
        keysError={keys.isError || groups.isError}
        poolSaved={!!progress.pool}
        routeSaved={!!progress.route}
        bind:routeSlug
        bind:poolMode
        bind:selectedPoolId
        bind:poolName
        bind:poolKind
        bind:keyIds={() => keyIds, (ids) => (chosenKeyIds = ids)}
        bind:translationChoice
        {translationProvider}
        {usesRunner}
        {canCreatePool}
        {paired}
        publishPending={!!progress.pendingPublish}
        existingPools={reusablePools}
        canReusePool={accountMode === 'existing' && !progress.pool && reusablePools.length > 0}
        projectKeys={availableKeys}
        busy={publishAction.busy}
        error={publishAction.error}
        onSubmit={(translation) => void createAndPublish(translation)}
        onBack={() => {
          publishAction.dismiss();
          translationChoice = undefined;
          step = 1;
        }}
      />
    {:else if publishedRoute}
      <div class="stack">
        {#if createKey && progress.pool && !progress.pool.api_key_ids.length}
          <Callout title="Route published">
            Create an inference key for <code>/code/{publishedRoute.slug}</code> to finish setting up access.
          </Callout>
          <RouteKey
            route={publishedRoute}
            pool={progress.pool}
            onBusyChange={(value) => (keyBusy = value)}
            onAssigned={(pool) => (progress = { ...progress, pool })}
          />
        {:else if hasKey || (createKey && progress.pool?.api_key_ids.length)}
          <p role="status">Route published. Configure your client below.</p>
        {:else}
          <Callout tone="warning" title="Route published">
            {#if !publishedPool?.api_key_ids.length}
              Assign an API key in <a href={resolve('code-mode/pools')}>Pools</a> before connecting.
            {:else}
              Check that an assigned key allows inference on this route in <a href={resolve('code-mode/pools')}>
                Pools
              </a>.
            {/if}
          </Callout>
        {/if}
        <ClientConfiguration route={publishedRoute} {preferredClient} {gatewayURL} {onGatewayURLChange} />
        <div class="form-actions is-sticky">
          <Button variant="primary" disabled={busy} onclick={close}>Done</Button>
        </div>
      </div>
    {/if}
  {/snippet}
</Dialog>

<style>
  .steps {
    display: flex;
    flex-wrap: wrap;
    gap: 0.625rem 1rem;
    padding-bottom: 1rem;
    margin-bottom: 1rem;
    border-bottom: 1px solid var(--border-hairline);
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
    list-style: none;
  }

  .steps li {
    display: inline-flex;
    align-items: center;
    gap: 0.4rem;
  }

  .steps li span {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 1.35rem;
    height: 1.35rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-pill);
    font-size: var(--text-caption);
    font-weight: 600;
  }

  .steps li.active {
    color: var(--foreground);
    font-weight: 600;
  }

  .steps li.active span,
  .steps li.done span {
    border-color: var(--foreground);
    background: var(--foreground);
    color: var(--surface);
  }
</style>
