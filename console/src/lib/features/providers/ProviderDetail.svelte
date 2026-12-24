<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import Tabs from '#lib/components/Tabs.svelte';
  import { page } from '$app/state';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { useQueryClient } from '@tanstack/svelte-query';
  import { deleteProvider } from './providers';
  import Advanced from '#lib/components/Advanced.svelte';
  import ProviderCommitmentEditor from './billing/ProviderCommitmentEditor.svelte';
  import ProviderCredentialPool from '#lib/features/providers/credentials/ProviderCredentialPool.svelte';
  import { focusErrorSummary } from '#lib/editing/focusError.js';
  import { providerKeys } from '#lib/domain/providers/api.js';
  import { guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
  import ConflictNotice from '#lib/components/ConflictNotice.svelte';
  import { errorMessage as providerDetailError } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import ProviderConfigurationSection from '#lib/features/providers/configuration/ProviderConfigurationSection.svelte';
  import ProviderCredentialsSection from '#lib/features/providers/credentials/ProviderCredentialsSection.svelte';
  import BillingImportSection from '#lib/features/providers/billing/BillingImportSection.svelte';
  import ProviderModelsSection from '#lib/features/providers/models/ProviderModelsSection.svelte';
  import ProviderValidationIssues from './ProviderValidationIssues.svelte';
  import { requiresGrant } from '#lib/features/providers/configuration/providerKindSpec.js';
  import { ProviderEditor } from './providerEditor.svelte';
  let { providerId }: { providerId: string } = $props();
  const editor = new ProviderEditor(
    () => providerId,
    () => page.url.searchParams.get('view') === 'models'
  );
  const queryClient = useQueryClient();
  const access = useRole();
  const canManage = $derived(editor.canManage);
  const snapshot = editor.snapshot;
  const providerKinds = editor.providerKinds;
  const providerSpec = $derived(editor.providerSpec);
  const editorView = $derived(editor.view);
  const busy = $derived(editorView.busy);
  const current = $derived(snapshot.data?.provider.id === providerId ? snapshot.data.provider : undefined);
  const loading = $derived(providerKinds.isPending || snapshot.isPending || Boolean(snapshot.data && !current));
  const VIEWS = [
    { key: 'settings', label: 'Settings' },
    { key: 'models', label: 'Models' }
  ] as const;
  const view = $derived(VIEWS.find((item) => item.key === page.url.searchParams.get('view'))?.key ?? 'settings');
  const tabs = $derived(
    VIEWS.map((item) => ({
      label: item.label,
      href:
        item.key === 'settings'
          ? resolve(`providers/${providerId}`)
          : `${resolve(`providers/${providerId}`)}?view=${item.key}`
    }))
  );
  guardUnsavedChanges(() => editorView.dirty);
</script>

<PageHeader
  back={{ href: resolve('providers'), label: 'Providers' }}
  title={current?.name ?? 'Provider'}
  description={current ? `Added by ${current.created_by_email ?? 'a removed account'}` : undefined}
>
  {#snippet actions()}
    {#if canManage && current}<a
        class="button button-secondary"
        href={`${resolve('providers/new')}?copy=${current.id}`}
      >
        Duplicate
      </a>{/if}
  {/snippet}
</PageHeader>
<Tabs label="Provider" {tabs} active={tabs[VIEWS.findIndex((item) => item.key === view)]?.href} />
<div class="notices">
  {#if editorView.refreshError}
    <Callout tone="danger">
      The provider change succeeded, but refreshing failed. {editorView.refreshError}
      {#snippet actions()}<Button
          small
          busy={busy === 'refresh'}
          disabled={Boolean(busy)}
          onclick={editor.retryRefresh}
        >
          Retry refresh
        </Button>{/snippet}
    </Callout>
  {/if}
  {#if editorView.error}<div class="inline-problem" role="alert" tabindex="-1" use:focusErrorSummary>
      {editorView.error}
      <ProviderValidationIssues issues={editorView.validationIssues} />
    </div>{/if}
  {#if editorView.notice}<Callout tone="success">
      {editorView.notice}
    </Callout>{/if}
  <ConflictNotice
    notice={editorView.concurrentNotice}
    onReload={editor.reload}
    onOverwrite={view === 'settings' && editorView.canOverwrite ? editor.overwrite : undefined}
    disabled={Boolean(busy)}
  />
  <QueryError
    query={providerKinds}
    message="Provider capabilities could not be loaded. Configuration editing is unavailable until a retry succeeds."
  />
  {#if current && !editorView.refreshError}
    <QueryError
      query={snapshot}
      message={`${providerDetailError(snapshot.error)} The last loaded provider remains available below.`}
    />
  {/if}
</div>

{#if loading}
  <Skeleton label="Loading provider…" rows={8} />
{:else if !current}
  <Callout tone="danger">
    {providerDetailError(snapshot.error)}
    {#snippet actions()}<Button small onclick={() => snapshot.refetch()}>Retry</Button>{/snippet}
  </Callout>
{:else}
  {#key editorView.explicitReloadEpoch}
    {#if current.pending_activation && current.active_revision != null}
      <div class="pending">
        <Callout tone="warning" title={`Revision ${current.active_revision} remains live`}>
          Use Save &amp; apply in Settings to publish pending changes.
        </Callout>
      </div>
    {/if}
    {#if view === 'settings'}
      <div class="detail-grid">
        <ProviderConfigurationSection {current} {providerSpec} {editor} />
        <div class="side stack">
          <ProviderCredentialsSection {current} {providerSpec} {editor} />
        </div>
      </div>
      <Advanced
        label="Billing, commitments & credential pool"
        defer
        open={page.url.hash === '#credential-pool-heading'}
      >
        {#if editorView.draft}
          <fieldset disabled={!canManage || Boolean(busy)}>
            <ProviderCommitmentEditor
              values={editorView.draft}
              disabled={!canManage || Boolean(busy)}
              onChange={editor.touch}
            />
          </fieldset>
        {/if}
        <BillingImportSection provider={current} {canManage} />
        <ProviderCredentialPool
          provider={current}
          {canManage}
          grant={Boolean(providerSpec && requiresGrant(providerSpec, current.configuration.auth_mode))}
          onChanged={editor.refresh}
        />
      </Advanced>
      {#if current.state !== 'active' && access.allows('DELETE /api/v1/providers/{provider_id}')}<ConfirmAction
          danger
          label="Delete provider"
          description={`Delete ${current.name} and its stored credentials. Providers referenced by active routes or usage history cannot be deleted`}
          identity={`${current.id}:${current.etag}`}
          disabled={Boolean(busy)}
          run={(requestId) => deleteProvider(current, requestId)}
          done={async () => {
            await queryClient.invalidateQueries({ queryKey: providerKeys.summaries });
            await goto(resolve('providers'));
          }}
        />{/if}
    {:else if view === 'models'}
      <ProviderModelsSection {editor} />
    {/if}
  {/key}
{/if}

<style>
  .notices > :global(*) {
    margin-block: var(--space);
  }

  .pending {
    margin-top: var(--space);
  }

  .detail-grid {
    display: grid;
    grid-template-columns: minmax(0, 1.35fr) minmax(18rem, 0.65fr);
    align-items: start;
    gap: var(--space);
    margin-top: var(--space);
  }

  .side {
    min-width: 0;
  }

  @media (max-width: 64rem) {
    .detail-grid {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
