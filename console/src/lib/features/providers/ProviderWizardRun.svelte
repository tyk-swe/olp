<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import ProviderBulkModels from './ProviderBulkModels.svelte';
  import {
    focusErrorSummary,
    focusFormError
  } from '#lib/editing/focusError.js';
  import { resolve } from '$app/paths';
  import ConflictNotice from '#lib/components/ConflictNotice.svelte';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import { untrack } from 'svelte';
  import ProviderActivationStage from '#lib/features/providers/ProviderActivationStage.svelte';
  import ProviderCapabilityReviewStage from '#lib/features/providers/ProviderCapabilityReviewStage.svelte';
  import ProviderConnectorForm from '#lib/features/providers/ProviderConnectorForm.svelte';
  import ProviderDiscoveryStage from '#lib/features/providers/ProviderDiscoveryStage.svelte';
  import GrantEnrollmentPanel from '#lib/features/providers/GrantEnrollmentPanel.svelte';
  import ProviderValidationIssues from '#lib/features/providers/ProviderValidationIssues.svelte';
  import { useProviderWizard } from '#lib/features/providers/wizard/wizard.svelte.js';

  let {
    copyFrom,
    onAddAnother
  }: { copyFrom: string | null; onAddAnother: () => void } = $props();

  const wizard = useProviderWizard(untrack(() => copyFrom));
  const { operation, saved, form, connection, models, activation } = wizard;
  const stepLabels = [
    'Connection',
    'Models and capabilities',
    'Activation'
  ] as const;
</script>

<PageHeader
  title="Add a provider"
  description="Credentials are write-only. Test reachability, review model capabilities, then activate."
>
  {#snippet actions()}
    <a class="button button-secondary" href={resolve('providers')}>
      {saved.provider ? 'Save and exit' : 'Cancel'}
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
        {#if wizard.step > index + 1}<NavIcon
            name="check"
            size={14}
          />{:else}{index + 1}{/if}
      </span>
      <span>
        {label}{#if wizard.step > index + 1}<span class="sr-only">
            , completed
          </span>{/if}
      </span>
    </li>
  {/each}
</ol>

<div class="wizard-body">
  {#if !wizard.canManage}
    <ReadOnlyNote>
      Your role can view providers but not connect or activate them.
    </ReadOnlyNote>
  {/if}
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
        query={form.kinds}
        loading="Loading provider capabilities…"
        failure="Provider capabilities could not be loaded. Retry before configuring a provider."
      >
        {#if form.draft && form.spec}
          <ProviderConnectorForm
            bind:draft={form.draft}
            providerKinds={form.kinds.data ?? []}
            selectedSpec={form.spec}
            busy={wizard.busy}
            lockKind={Boolean(saved.provider)}
            errors={operation.fieldErrors}
            issues={operation.issues}
            grantEnrolled={connection.grantEnrolled}
            onSubmit={async (event) => {
              event.preventDefault();
              const root = (event.currentTarget as HTMLFormElement).closest(
                'main'
              );
              await connection.submit();
              if (root) await focusFormError(root);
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
      <ProviderDiscoveryStage
        provider={saved.provider}
        probe={saved.probe}
        bind:manualModelNames={models.manualNames}
        error={operation.fieldErrors.manualModelNames}
        busy={wizard.busy}
        onDiscover={models.discover}
        onDeclareModels={models.declare}
      />
      <ProviderBulkModels
        provider={saved.provider}
        canManage={wizard.canManage}
        onChanged={async () => {
          await saved.refetch();
        }}
      />
      <section class="section" aria-labelledby="capability-heading">
        <ProviderCapabilityReviewStage
          provider={saved.provider}
          models={saved.models.data?.items ?? []}
          modelsPending={saved.models.isPending}
          modelsError={saved.models.isError}
          capabilityOptions={saved.capabilityOptions.data?.capabilities ?? []}
          optionsPending={saved.capabilityOptions.isPending}
          optionsError={saved.capabilityOptions.isError}
          busy={wizard.busy}
          reloadVersion={wizard.reviewVersion}
          certificationResults={models.certificationResults}
          pagination={saved.pagination}
          nextCursor={saved.models.data?.nextCursor}
          onSave={models.review}
          onCertify={models.certify}
          onRetryModels={() => saved.refetch()}
        />
      </section>
      <div class="form-actions is-sticky">
        <button
          class="button button-quiet"
          type="button"
          onclick={wizard.goBack}
          disabled={Boolean(wizard.busy)}
        >
          Back
        </button>
        <button
          class="button button-primary"
          type="button"
          disabled={Boolean(wizard.busy)}
          onclick={wizard.continueToActivation}
        >
          Continue to activation
        </button>
      </div>
    {:else if wizard.step === 3 && saved.provider}
      <ProviderActivationStage
        provider={saved.provider}
        activated={saved.provider.state === 'active'}
        busy={wizard.busy}
        onBack={wizard.goBack}
        onTest={activation.test}
        onActivate={activation.activate}
        {onAddAnother}
      />
    {/if}
  {/if}
</div>

<style>
  .step-progress {
    display: none;
    margin-top: 1.5rem;
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }

  .steps {
    display: grid;
    max-width: 66rem;
    grid-template-columns: repeat(3, minmax(0, 1fr));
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
    background: var(--primary);
    color: var(--primary-foreground);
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
    display: grid;
    max-width: 66rem;
    gap: var(--space);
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
