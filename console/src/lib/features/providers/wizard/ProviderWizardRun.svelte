<script lang="ts">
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
  import ProviderConnectorForm from '#lib/features/providers/configuration/ProviderConnectorForm.svelte';
  import GrantEnrollmentPanel from '#lib/features/providers/credentials/GrantEnrollmentPanel.svelte';
  import ProviderValidationIssues from '#lib/features/providers/ProviderValidationIssues.svelte';
  import { useProviderWizard } from './wizard.svelte.js';

  let { copyFrom, onAddAnother }: { copyFrom: string | null; onAddAnother: () => void } = $props();

  const wizard = useProviderWizard(untrack(() => copyFrom));
  const { operation, saved, form, connection, models, activation } = wizard;
  const stepLabels = ['Connect', 'Select models & activate'] as const;
</script>

{#if wizard.complete}
  <section class="card completion stack">
    <h1>Provider activated</h1>
    <p>{saved.provider?.name} is ready to use.</p>
    <div class="form-actions">
      <a class="button button-primary" href={resolve('routes/new')}>Create a route</a>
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
              onSubmit={async (event) => {
                event.preventDefault();
                const root = (event.currentTarget as HTMLFormElement).closest('main');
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
        <section class="card completion stack">
          {#if models.needsRefresh}
            <Callout tone="danger">
              The discovered models could not be loaded.
              {#snippet actions()}<Button disabled={Boolean(wizard.busy)} onclick={models.retry}>
                  Retry
                </Button>{/snippet}
            </Callout>
          {:else}
            <ProviderModelList
              items={saved.items}
              busy={Boolean(wizard.busy || activation.pending)}
              selection={models.selection}
              select={models.select}
              bind:manualNames={models.manualNames}
              error={operation.fieldErrors.manualModelNames}
              hint={models.hint}
              declare={models.declare}
            />
          {/if}
          <div class="form-actions is-sticky">
            <Button
              variant="quiet"
              onclick={wizard.goBack}
              disabled={Boolean(wizard.busy || activation.pending || models.needsRefresh)}
            >
              Back
            </Button>
            <Button
              variant="primary"
              onclick={activation.activate}
              busy={wizard.busy === 'activate'}
              disabled={Boolean(wizard.busy || models.needsRefresh || !models.selection.size)}
            >
              Activate provider
            </Button>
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
