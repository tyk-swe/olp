<script lang="ts">
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { apiKeyQueries } from '#lib/domain/api-keys/queries.js';
  import { getProvider } from '#lib/domain/providers/api.js';
  import { providerKeys } from '#lib/domain/providers/providerKeys.js';
  import { providerQueries } from '#lib/domain/providers/queries.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { COLLECTION_PAGE_SIZE } from '#lib/management/pageSizes.js';
  import { collectCursorPages } from '#lib/management/pagination.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    listCodeAccounts,
    listCodePools,
    type CodePool,
    type CodeRoute
  } from './api';
  import ClientConfiguration from './ClientConfiguration.svelte';
  import { codeKeys } from './codeKeys';
  import { validateAccount } from './drafts';
  import { mutationError, suggestRouteSlug } from './presentation';
  import {
    runWizardProvision,
    validateWizardStep2,
    type WizardProgress
  } from './setupWizard';
  import SetupWizardAccountStep from './SetupWizardAccountStep.svelte';
  import SetupWizardRouteStep from './SetupWizardRouteStep.svelte';

  let {
    projectId,
    gatewayURL,
    onGatewayURLChange,
    onClose
  }: {
    projectId: string;
    gatewayURL: string;
    onGatewayURLChange: (value: string) => void;
    onClose: () => void;
  } = $props();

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
  let chatToAntigravity = $state(false);
  let step1Error = $state('');
  let step2Error = $state('');

  let progress = $state<WizardProgress>({
    account: null,
    pool: null,
    route: null
  });
  let publishedRoute = $state<CodeRoute | null>(null);

  const existingAccounts = createQuery(() => ({
    queryKey: codeKeys.inventory(projectId, 'wizard-accounts'),
    queryFn: ({ signal }) =>
      collectCursorPages((cursor) =>
        listCodeAccounts(
          { project_id: projectId, cursor, limit: COLLECTION_PAGE_SIZE },
          signal
        )
      )
  }));
  const existingPools = createQuery(() => ({
    queryKey: codeKeys.inventory(projectId, 'wizard-pools'),
    queryFn: ({ signal }) =>
      collectCursorPages((cursor) =>
        listCodePools(
          { project_id: projectId, cursor, limit: COLLECTION_PAGE_SIZE },
          signal
        )
      )
  }));
  const keys = createQuery(() => ({
    ...apiKeyQueries.all(),
    enabled: access.allows('GET /api/v1/api-keys')
  }));
  const credentials = createQuery(() => ({
    ...providerQueries.credentials(providerId),
    enabled: !!providerId
  }));
  const selectedProvider = createQuery(() => ({
    queryKey: providerKeys.detail(providerId),
    queryFn: ({ signal }) => getProvider(providerId, signal),
    enabled: accountMode === 'new' && !!providerId
  }));

  const eligibleAccounts = $derived(
    (existingAccounts.data ?? []).filter((account) => account.enabled)
  );
  const reusablePools = $derived(
    accountMode === 'existing' && selectedAccountId
      ? (existingPools.data ?? []).filter((pool) =>
          pool.account_ids.includes(selectedAccountId)
        )
      : []
  );
  const requiresAntigravityOptIn = $derived(
    accountMode === 'existing'
      ? eligibleAccounts.find((item) => item.id === selectedAccountId)
          ?.adapter === 'antigravity'
      : selectedProvider.data?.configuration.profile_id ===
          'antigravity-subscription'
  );
  const projectKeys = $derived(
    (keys.data ?? []).filter(
      (key) =>
        key.project_id === projectId &&
        !key.revoked_at &&
        (poolKind === 'shared' || key.created_by === access.user?.id)
    )
  );
  const enrolledCredentials = $derived(
    (credentials.data ?? []).filter((item) => item.grant && !item.revoked_at)
  );

  $effect(() => {
    if (providerId && !credentialId && enrolledCredentials.length > 0) {
      credentialId = enrolledCredentials[0].id;
    }
  });

  $effect(() => {
    if (poolMode !== 'existing') return;
    if (reusablePools.length === 0) {
      poolMode = 'new';
      selectedPoolId = '';
    } else if (!reusablePools.some((pool) => pool.id === selectedPoolId)) {
      selectedPoolId = reusablePools[0].id;
    }
  });

  const activeModels = $derived(
    accountMode === 'existing'
      ? (eligibleAccounts.find((item) => item.id === selectedAccountId)
          ?.models ?? [])
      : accountModels
  );

  function goToStep2() {
    step1Error = '';
    if (accountMode === 'existing') {
      const chosen = eligibleAccounts.find(
        (item) => item.id === selectedAccountId
      );
      if (!chosen) {
        step1Error = 'Choose an account to continue.';
        return;
      }
      routeSlug = suggestRouteSlug(`${chosen.adapter ?? chosen.name}-coding`);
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
    routeSlug = suggestRouteSlug(`${accountName}-coding`);
    step = 2;
  }

  async function createAndPublish() {
    step2Error = '';
    const submission = {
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
      requiresAntigravityOptIn,
      chatToAntigravity: requiresAntigravityOptIn ? chatToAntigravity : false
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
        bind:chatToAntigravity
        {requiresAntigravityOptIn}
        poolKindLocked={!!progress.pool}
        slugLocked={!!progress.route}
        publishPending={!!progress.pendingPublishRequestId}
        existingPools={reusablePools}
        canReusePool={accountMode === 'existing' &&
          !progress.pool &&
          reusablePools.length > 0}
        {projectKeys}
        busy={publishAction.busy}
        error={step2Error}
        onSubmit={() => void createAndPublish()}
        onBack={() => (step = 1)}
      />
    {:else if publishedRoute}
      <div class="wizard-body">
        <Callout tone="success" title={`/code/${publishedRoute.slug} is ready`}>
          Copy the client setup below and set <code>OLP_API_KEY</code> in your shell
          to start coding.
        </Callout>
        <ClientConfiguration
          route={publishedRoute}
          {gatewayURL}
          {onGatewayURLChange}
        />
        <div class="form-actions is-sticky">
          <button type="button" class="button button-primary" onclick={close}>
            Done
          </button>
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

  .wizard-body {
    display: grid;
    gap: 1rem;
  }
</style>
