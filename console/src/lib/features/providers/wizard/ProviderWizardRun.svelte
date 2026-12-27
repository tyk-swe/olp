<script lang="ts">
  import InputField from '#lib/components/InputField.svelte';
  import { validRouteSlug } from '#lib/routeIdentity.js';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import ProviderModelList from '#lib/features/providers/models/ProviderModelList.svelte';
  import { focusErrorSummary, focusFormError } from '#lib/editing/focusError.js';
  import { resolve } from '$app/paths';
  import ConflictNotice from '#lib/components/ConflictNotice.svelte';
  import { untrack } from 'svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import { getOverview, overviewKeys } from '#lib/features/overview/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import ProviderConnectorForm from '#lib/features/providers/configuration/ProviderConnectorForm.svelte';
  import GrantEnrollmentPanel from '#lib/features/providers/credentials/GrantEnrollmentPanel.svelte';
  import ProviderValidationIssues from '#lib/features/providers/ProviderValidationIssues.svelte';
  import BulkRoutePublishPanel from '#lib/features/routes/BulkRoutePublishPanel.svelte';
  import type { BatchRouteConflictPolicy } from '#lib/features/routes/api.js';
  import {
    defaultSlugForModel,
    formatBulkPublishSummary,
    validateBulkSlugs,
    type BulkPublishCandidate,
    type SlugFormat
  } from '#lib/features/routes/bulkPublish.js';
  import { useProviderWizard } from './wizard.svelte.js';

  let { copyFrom, onAddAnother }: { copyFrom: string | null; onAddAnother: () => void } = $props();

  const access = useRole();
  const wizard = useProviderWizard(untrack(() => copyFrom));
  const { operation, saved, form, connection, models, activation } = wizard;
  const selectedModels = $derived(saved.items.filter((model) => models.selection.has(model.id)));
  const single = $derived(wizard.canPublish && selectedModels.length === 1 ? selectedModels[0] : undefined);
  const bulk = $derived(wizard.canPublish && selectedModels.length >= 2);
  const hasPublishedRoutes = $derived(Boolean(activation.published || activation.publishedBatch));
  const primaryPublishedSlug = $derived(activation.published || activation.publishedBatch?.created[0] || null);
  const overview = createQuery(() => ({
    queryKey: overviewKeys.summary(),
    queryFn: ({ signal }) => getOverview(signal),
    enabled: wizard.complete && hasPublishedRoutes && access.allows('GET /api/v1/overview')
  }));
  const canCreateKey = $derived(access.allows('POST /api/v1/api-keys'));
  const canTestPlayground = $derived(access.allows('POST /api/v1/playground'));
  const publishedHandoff = $derived.by(() => {
    if (!hasPublishedRoutes) return null;
    if (overview.data?.usable_api_key) {
      return canTestPlayground && primaryPublishedSlug
        ? {
            label: 'Test in Playground',
            href: `${resolve('playground')}?route=${encodeURIComponent(primaryPublishedSlug)}`
          }
        : null;
    }
    if (canCreateKey) {
      return { label: 'Create an API key', href: resolve('keys/new') };
    }
    return null;
  });
  const suggested = $derived(single?.upstream_model);
  let slug = $derived(suggested && validRouteSlug(suggested) ? suggested : '');
  let slugFormat = $state<SlugFormat>('provider_prefix');
  let conflictPolicy = $state<BatchRouteConflictPolicy>('skip_existing');
  let customSlugs = $state<Record<string, string>>({});

  const bulkCandidates = $derived<BulkPublishCandidate[]>(
    selectedModels.map((model) => ({
      id: model.id,
      providerId: saved.provider?.id ?? '',
      providerName: saved.provider?.name ?? '',
      providerKind: saved.provider?.configuration.kind,
      upstreamModel: model.upstream_model,
      displayName: model.display_name,
      operations: [...new Set(model.capabilities.map((capability) => capability.operation))],
      projectId: saved.provider?.project_id ?? null
    }))
  );

  const bulkSlugs = $derived(
    Object.fromEntries(
      bulkCandidates.map((candidate) => [
        candidate.id,
        candidate.id in customSlugs
          ? customSlugs[candidate.id]
          : defaultSlugForModel(candidate.upstreamModel, slugFormat, candidate.providerName, candidate.providerKind)
      ])
    )
  );

  const bulkEntries = $derived(
    bulkCandidates.map((candidate) => ({ id: candidate.id, slug: bulkSlugs[candidate.id] ?? '' }))
  );

  const bulkErrors = $derived(validateBulkSlugs(bulkEntries));
  const bulkValid = $derived(bulkEntries.length >= 2 && Object.keys(bulkErrors).length === 0);

  function changeSlugFormat(next: SlugFormat) {
    slugFormat = next;
    customSlugs = {};
  }

  function editBulkSlug(id: string, value: string) {
    customSlugs = { ...customSlugs, [id]: value };
  }

  let activatingWithSlug = $state(false);
  $effect(() => {
    if (!wizard.busy) activatingWithSlug = false;
  });
  const stepLabels = ['Connect', 'Select models & activate'] as const;
</script>

{#if wizard.complete}
  <section class="card completion stack">
    <h1>Provider activated</h1>
    {#if activation.publishedBatch}
      <p>{formatBulkPublishSummary(activation.publishedBatch)}</p>
      {#if activation.publishedBatch.skipped.length > 0}
        <p class="muted">
          Skipped existing slugs:
          {#each activation.publishedBatch.skipped as item, index (item.slug)}{#if index > 0},
            {/if}<code>{item.slug}</code>{/each}.
        </p>
      {/if}
    {:else if activation.published}
      <p>Route <code>{activation.published}</code> is published. Use this model name with an authorized key.</p>
    {:else}<p>{saved.provider?.name} is ready to use.</p>{/if}
    <div class="form-actions">
      {#if hasPublishedRoutes}
        {#if publishedHandoff}
          <a class="button button-primary" href={publishedHandoff.href}>{publishedHandoff.label}</a>
        {/if}
        <a class="button {publishedHandoff ? 'button-secondary' : 'button-primary'}" href={resolve('routes')}>
          View routes
        </a>
      {:else if wizard.canPublish}
        <a class="button button-primary" href={resolve('routes/new')}>Create a route</a>
      {/if}
      <a class="button button-secondary" href={resolve(`providers/${saved.id}`)}>View provider</a>
      <Button variant="quiet" onclick={onAddAnother}>Add another</Button>
    </div>
  </section>
{:else}
  <PageHeader title="Add a provider">
    {#snippet actions()}
      <a class="button button-secondary" href={resolve('providers')}>
        {saved.provider ? 'Exit setup' : 'Cancel'}
      </a>
    {/snippet}
  </PageHeader>
  <p class="step-progress" aria-hidden="true">
    Step {wizard.step} of {stepLabels.length}
  </p>
  <ol class="steps" aria-label="Provider setup progress">
    {#each stepLabels as label, index (label)}
      <li
        class:current={wizard.step === index + 1}
        class:complete={wizard.step > index + 1}
        aria-current={wizard.step === index + 1 ? 'step' : undefined}
      >
        <span class="marker" aria-hidden="true">
          {#if wizard.step > index + 1}<NavIcon name="check" size={14} />{:else}{index + 1}{/if}
        </span>
        <span>
          {label}{#if wizard.step > index + 1}<span class="sr-only"> , completed </span>{/if}
        </span>
      </li>
    {/each}
  </ol>

  <div class="wizard-body stack">
    {#if operation.error}<div
        class="inline-problem"
        role="alert"
        tabindex="-1"
        data-error-summary
        use:focusErrorSummary
      >
        {operation.error}
        <ProviderValidationIssues issues={operation.issues} />
      </div>{/if}
    {#if operation.notice}<Callout tone="success">
        {operation.notice}
      </Callout>{/if}
    <p class="sr-only" role="status">
      {wizard.busy ? 'Operation in progress. Please wait.' : ''}
    </p>
    <ConflictNotice
      notice={operation.conflict ? 'conflict' : null}
      onReload={wizard.reload}
      disabled={Boolean(wizard.busy)}
    />

    {#if wizard.canManage}
      {#if wizard.step === 1}
        <QueryView
          query={form.metadata}
          loading="Loading provider capabilities…"
          failure="Provider capabilities could not be loaded. Retry before configuring a provider."
        >
          {#if form.draft && form.spec}
            <ProviderConnectorForm
              bind:draft={form.draft}
              choices={form.choices}
              manual={form.manual}
              selectedSpec={form.spec}
              busy={wizard.busy}
              lockKind={Boolean(saved.id)}
              errors={operation.fieldErrors}
              issues={operation.issues}
              grantEnrolled={connection.grantEnrolled}
              onEdit={() => operation.clearFeedback()}
              onTest={async (event) => {
                const root = (event.currentTarget as HTMLElement).closest('main');
                await connection.testConnection();
                await focusFormError(root);
              }}
              onSubmit={async (event) => {
                event.preventDefault();
                const root = (event.currentTarget as HTMLFormElement).closest('main');
                await connection.submit();
                await focusFormError(root);
              }}
            />
            {#if connection.grant.enrollment}<GrantEnrollmentPanel
                profileId={saved.provider?.configuration.profile_id}
                enrollment={connection.grant.enrollment}
                bind:input={connection.grant.input}
                busy={wizard.busy}
                onContinue={() => connection.grant.continue()}
                onPoll={() => connection.grant.poll()}
                onCancel={() => connection.grant.cancel()}
              />{/if}
          {/if}
        </QueryView>
      {:else if wizard.step === 2 && saved.provider}
        <section class="card completion stack" class:bulk-card={bulk && !models.needsRefresh}>
          {#if models.needsRefresh}
            <Callout tone="danger">
              The discovered models could not be loaded.
              {#snippet actions()}<Button
                  busy={wizard.busy === 'refresh'}
                  disabled={Boolean(wizard.busy)}
                  onclick={models.retry}
                >
                  Retry
                </Button>{/snippet}
            </Callout>
          {:else if bulk}
            <div class="bulk-workspace">
              <div class="bulk-column stack">
                <h2>Discovered models</h2>
                <ProviderModelList
                  items={saved.items}
                  busy={Boolean(wizard.busy || activation.pending)}
                  busyAction={wizard.busy}
                  selection={models.selection}
                  select={models.select}
                  bind:manualNames={models.manualNames}
                  error={operation.fieldErrors.manualModelNames}
                  hint={models.hint}
                  declare={models.declare}
                />
              </div>
              <div class="bulk-column">
                <BulkRoutePublishPanel
                  candidates={bulkCandidates}
                  slugs={bulkSlugs}
                  {slugFormat}
                  bind:conflictPolicy
                  errors={bulkErrors}
                  busy={Boolean(wizard.busy)}
                  onFormatChange={changeSlugFormat}
                  onSlugChange={editBulkSlug}
                />
              </div>
            </div>
          {:else}
            <ProviderModelList
              items={saved.items}
              busy={Boolean(wizard.busy || activation.pending)}
              busyAction={wizard.busy}
              selection={models.selection}
              select={models.select}
              bind:manualNames={models.manualNames}
              error={operation.fieldErrors.manualModelNames}
              hint={models.hint}
              declare={models.declare}
            />
          {/if}
          {#if single && !models.needsRefresh}
            <InputField
              label="Model slug"
              bind:value={slug}
              disabled={Boolean(wizard.busy)}
              hint="Publish this model in the provider’s project with compatible translation for generation. Keys with all-route access can use it immediately."
              error={slug && !validRouteSlug(slug) ? 'Enter a valid route slug.' : undefined}
            />
          {/if}
          {#if activation.activated}<Callout tone="warning">
              The provider is active. You can retry publication or finish without a route.
            </Callout>{/if}
          <div class="form-actions is-sticky">
            <Button
              variant="quiet"
              onclick={wizard.goBack}
              disabled={Boolean(wizard.busy || activation.pending || models.needsRefresh)}
            >
              Back
            </Button>
            <Button
              variant={single || bulk ? 'secondary' : 'primary'}
              onclick={() => {
                activatingWithSlug = false;
                void activation.activate();
              }}
              busy={wizard.busy === 'activate' && !activatingWithSlug}
              disabled={Boolean(wizard.busy || models.needsRefresh || !models.selection.size)}
            >
              {activation.activated ? 'Finish without route' : 'Activate provider'}
            </Button>
            {#if single && !models.needsRefresh}
              <Button
                variant="primary"
                busy={wizard.busy === 'activate' && activatingWithSlug}
                onclick={() => {
                  activatingWithSlug = true;
                  void activation.activate(slug.trim());
                }}
                disabled={Boolean(wizard.busy || !validRouteSlug(slug))}
              >
                {activation.activated ? 'Retry publication' : 'Activate & publish'}
              </Button>
            {:else if bulk && !models.needsRefresh}
              <Button
                variant="primary"
                busy={wizard.busy === 'activate' && activatingWithSlug}
                onclick={() => {
                  activatingWithSlug = true;
                  void activation.activate({ entries: bulkEntries, conflictPolicy });
                }}
                disabled={Boolean(wizard.busy || !bulkValid)}
              >
                {activation.activated ? 'Retry publication' : `Activate & publish ${bulkCandidates.length} routes`}
              </Button>
            {/if}
          </div>
        </section>
      {/if}
    {/if}
  </div>
{/if}

<style>
  .completion {
    padding: var(--pad-card);
  }
  .bulk-workspace {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 1.5rem;
  }
  .bulk-column {
    min-width: 0;
  }
  .bulk-column:last-child {
    padding-left: 1.5rem;
    border-left: 1px solid var(--border-hairline);
  }
  @media (max-width: 56rem) {
    .bulk-workspace {
      grid-template-columns: 1fr;
    }
    .bulk-column:last-child {
      padding-top: 1.25rem;
      padding-left: 0;
      border-top: 1px solid var(--border-hairline);
      border-left: 0;
    }
  }
  .step-progress {
    display: none;
    margin-top: 1.5rem;
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }

  .steps {
    display: grid;
    max-width: 66rem;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 0.75rem;
    margin: 1.5rem 0 1.25rem;
  }

  .steps li {
    display: flex;
    align-items: center;
    gap: 0.625rem;
    padding-bottom: 0.75rem;
    border-bottom: 2px solid var(--border-hairline);
    color: var(--foreground-subtle);
    font-size: var(--text-body-sm);
  }

  .marker {
    display: grid;
    width: 1.75rem;
    height: 1.75rem;
    flex: none;
    place-items: center;
    border: 1px solid var(--border);
    border-radius: var(--radius-pill);
    font-size: var(--text-caption);
    font-variant-numeric: tabular-nums;
  }

  .steps li.current {
    border-bottom-color: var(--foreground);
    color: var(--foreground);
    font-weight: 600;
  }

  .current .marker {
    border-color: transparent;
    background: var(--foreground);
    color: var(--canvas);
  }

  .steps li.complete {
    border-bottom-color: var(--border-strong);
    color: var(--foreground-muted);
  }

  .complete .marker {
    border-color: var(--border-strong);
    color: var(--foreground);
  }

  .wizard-body {
    max-width: 66rem;
  }

  @media (max-width: 40rem) {
    .step-progress {
      display: block;
    }

    .steps {
      grid-template-columns: 1fr;
      margin-top: 0.5rem;
    }

    .steps li:not(.current) {
      display: none;
    }
  }

  @media (forced-colors: active) {
    .current .marker {
      border-color: CanvasText;
    }
  }
</style>
