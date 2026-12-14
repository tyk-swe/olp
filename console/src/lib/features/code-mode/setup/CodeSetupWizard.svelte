<script lang="ts">
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { apiKeyQueries } from '#lib/domain/api-keys/queries.js';
  import { providerQueries } from '#lib/domain/providers/queries.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { type CodePool, type CodeRoute } from '#lib/features/code-mode/api.js';
  import ClientConfiguration from '#lib/features/code-mode/clients/ClientConfiguration.svelte';
  import { codeKeys } from '#lib/features/code-mode/api.js';
  import { codeQueries } from '#lib/features/code-mode/queries.svelte.js';
  import { validateAccount } from '#lib/features/code-mode/drafts.js';
  import { ownedPairedQuery } from '../runners/runnerKeys.js';
  import { poolAccounts } from '#lib/features/code-mode/inventory.js';
  import { mutationError, runnerProtocol, suggestRouteSlug } from '#lib/features/code-mode/presentation.js';
  import {
    runWizardProvision,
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
    onClose
  }: { projectId: string; gatewayURL: string; onGatewayURLChange: (value: string) => void; onClose: () => void } =
    $props();

  const access = useRole();
  const client = useQueryClient();
  const publishAction = useMutation();

  let step = $state<1 | 2 | 3>(1);
  let accountMode = $state<'new' | 'existing'>('new');
  let selectedAccountId = $state('');
  let providerId = $state('');
  let credentialId = $state('');
  let accountName = $state('');
  let accountModels = $state<string[]>([]);
  let enrolling = $state(false);

  let poolMode = $state<'new' | 'existing'>('new');
  let selectedPoolId = $state('');
  let poolName = $state('Personal subscriptions');
  let poolKind = $state<CodePool['kind']>('personal');
  let keyIds = $state<string[]>([]);
  let routeSlug = $state('team-coding');
  let translation = $state(false);
  let step1Error = $state('');
  let step2Error = $state('');

  let progress = $state<WizardProgress>({ account: null, pool: null, route: null });
  let publishedRoute = $state<CodeRoute | null>(null);

  const existingAccounts = createQuery(() => codeQueries.allAccounts(projectId));
  const existingPools = createQuery(() => codeQueries.allPools(projectId));
  const keys = createQuery(() => ({ ...apiKeyQueries.all(), enabled: access.allows('GET /api/v1/api-keys') }));
  const credentials = createQuery(() => ({ ...providerQueries.credentials(providerId), enabled: !!providerId }));
  const selectedProvider = createQuery(() => ({
    ...providerQueries.detail(providerId),
    enabled: accountMode === 'new' && !!providerId
  }));

  const eligibleAccounts = $derived(
    (existingAccounts.data ?? []).filter((account) => account.enabled && account.runner?.billing !== 'metered')
  );
  const selectedAccount = $derived(
    accountMode === 'existing' ? eligibleAccounts.find((item) => item.id === selectedAccountId) : undefined
  );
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
  const projectKeys = $derived(
    (keys.data ?? []).filter(
      (key) =>
        key.project_id === projectId && !key.revoked_at && (poolKind === 'shared' || key.created_by === access.user?.id)
    )
  );
  const enrolledCredentials = $derived((credentials.data ?? []).filter((item) => item.grant && !item.revoked_at));

  $effect(() => {
    if (providerId && !credentialId && enrolledCredentials.length > 0) {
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
  const usesRunner = $derived(
    poolMode === 'new'
      ? paired
      : assigned.some(
          (account) =>
            account.runner?.placement === 'paired' && account.models.some((model) => activeModels.includes(model))
        )
  );

  function goToStep2() {
    step1Error = '';
    if (accountMode === 'existing') {
      const chosen = selectedAccount;
      if (!chosen) {
        step1Error = 'Choose an account to continue.';
        return;
      }
      if (progress.pool && !progress.pool.account_ids.includes(chosen.id) && paired) {
        step1Error = 'A paired account can only be added to a new personal pool.';
        return;
      }
      if (!canCreatePool && !progress.pool && !reusablePools.length) {
        step1Error =
          owned.isFetching || existingPools.isFetching
            ? 'Your pools and paired accounts are loading. Try again in a moment.'
            : 'No approved models are available in an existing pool. Only the runner owner can create a personal pool. Use Sharing for a shared pool.';
        return;
      }
      if (paired && poolKind !== 'personal' && !progress.pool) {
        poolKind = 'personal';
        keyIds = [];
      }
      if (!canCreatePool && !progress.pool) poolMode = 'existing';
      if (!selectedPool) {
        selectedPoolId = reusablePools[0]?.id ?? '';
        if (!selectedPoolId) poolMode = 'new';
      }
      const seed = chosen.credential_id === null ? chosen.name : (chosen.adapter ?? chosen.name);
      routeSlug = suggestRouteSlug(`${seed}-coding`);
      step = 2;
      return;
    }
    const check = validateAccount({
      projectId,
      name: accountName,
      providerId,
      credentialId,
      models: accountModels,
      qwenTokenPlan: false,
      cycleAnchor: '',
      maxConcurrency: undefined,
      enabled: true,
      extraUsageAdapter: null,
      extraUsage: '',
      recordedExtraUsage: null
    });
    if (!check.ok) {
      step1Error =
        Object.values(check.fieldErrors).find(Boolean) ??
        check.formError ??
        'Complete the subscription account details first.';
      return;
    }
    poolMode = 'new';
    routeSlug = suggestRouteSlug(`${accountName}-coding`);
    step = 2;
  }

  async function createAndPublish() {
    step2Error = '';
    if (poolMode === 'new' && paired && !progress.pool && (!canCreatePool || poolKind !== 'personal')) {
      step2Error = 'Only the runner owner can add this account to a new personal pool.';
      return;
    }
    const submission: WizardSubmission = {
      projectId,
      userId: access.user?.id ?? '',
      accountMode,
      selectedAccountId,
      providerId,
      credentialId,
      accountName: accountName.trim(),
      models: activeModels,
      poolMode,
      selectedPoolId,
      poolName: poolName.trim(),
      poolKind,
      keyIds: [...keyIds],
      routeSlug: routeSlug.trim(),
      translationProvider,
      translation
    };
    const issue = validateWizardStep2(submission);
    if (issue) {
      step2Error = issue;
      return;
    }
    await publishAction.submit(
      submission,
      (input, requestId) =>
        runWizardProvision(input, requestId, progress, (next) => {
          progress = next;
        }),
      async (published) => {
        publishedRoute = published;
        step = 3;
        notify(`Route /code/${published.slug} is live.`);
        await client.invalidateQueries({ queryKey: codeKeys.root });
      },
      { failure: (cause) => mutationError(cause) }
    );
    if (publishAction.error) step2Error = publishAction.error;
  }
</script>

<Dialog
  title="Quick setup"
  description="Connect a subscription, publish a route, and get ready-to-paste client configuration."
  placement="side"
  size="wide"
  busy={publishAction.busy || enrolling}
  canClose={() => !publishAction.busy && !enrolling}
  {onClose}
>
  {#snippet children(close)}
    <ol class="steps" aria-label="Setup steps">
      <li class:active={step === 1} class:done={step > 1}>
        <span>1</span> Subscription
      </li>
      <li class:active={step === 2} class:done={step > 2}>
        <span>2</span> Access & route
      </li>
      <li class:active={step === 3}><span>3</span> Connect client</li>
    </ol>

    {#if step === 1}
      <SetupWizardAccountStep
        {projectId}
        bind:accountMode
        bind:selectedAccountId
        bind:providerId
        bind:credentialId
        bind:accountName
        bind:accountModels
        bind:enrolling
        providerLocked={!!progress.account}
        {eligibleAccounts}
        {enrolledCredentials}
        error={step1Error}
        onContinue={goToStep2}
        onCancel={close}
      />
    {:else if step === 2}
      <SetupWizardRouteStep
        bind:routeSlug
        bind:poolMode
        bind:selectedPoolId
        bind:poolName
        bind:poolKind
        bind:keyIds
        bind:translation
        {translationProvider}
        {usesRunner}
        {canCreatePool}
        poolKindLocked={!!progress.pool || paired}
        slugLocked={!!progress.route}
        publishPending={!!progress.pendingPublishRequestId}
        existingPools={reusablePools}
        canReusePool={accountMode === 'existing' && !progress.pool && reusablePools.length > 0}
        {projectKeys}
        busy={publishAction.busy}
        error={step2Error}
        onSubmit={() => void createAndPublish()}
        onBack={() => (step = 1)}
      />
    {:else if publishedRoute}
      <div class="wizard-body">
        <Callout tone="success" title={`/code/${publishedRoute.slug} is ready`}>
          Copy the client setup below and set <code>OLP_API_KEY</code> in your shell to start coding.
        </Callout>
        <ClientConfiguration route={publishedRoute} {gatewayURL} {onGatewayURLChange} />
        <div class="form-actions is-sticky">
          <Button variant="primary" onclick={close}>Done</Button>
        </div>
      </div>
    {/if}
  {/snippet}
</Dialog>

<style>
  .steps {
    display: flex;
    flex-wrap: wrap;
    gap: 0.75rem 1.25rem;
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
