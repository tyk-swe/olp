<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import Tabs from '#lib/components/Tabs.svelte';
  import { page } from '$app/state';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { useQueryClient } from '@tanstack/svelte-query';
  import { deleteProvider } from './providers';
  import ProviderBulkModels from './ProviderBulkModels.svelte';
  import ProviderCredentialPool from './ProviderCredentialPool.svelte';
  import { focusErrorSummary } from '#lib/editing/focusError.js';
  import { providerKeys } from '#lib/domain/providers/providerKeys.js';
  import { guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
  import ConflictNotice from '#lib/components/ConflictNotice.svelte';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import { errorMessage as providerDetailError } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import ProviderConfigurationSection from './ProviderConfigurationSection.svelte';
  import ProviderCredentialsSection from './ProviderCredentialsSection.svelte';
  import BillingImportSection from './BillingImportSection.svelte';
  import ProviderModelsSection from './ProviderModelsSection.svelte';
  import ProviderRevisionsSection from './ProviderRevisionsSection.svelte';
  import ProviderValidationIssues from './ProviderValidationIssues.svelte';
  import { requiresGrant } from './providerKindSpec';
  import { ProviderEditor } from './providerEditor.svelte';
  let { providerId }: { providerId: string } = $props();
  const editor = new ProviderEditor(() => providerId);
  const queryClient = useQueryClient();
  const access = useRole();
  const canManage = $derived(editor.canManage);
  const snapshot = editor.snapshot;
  const providerKinds = editor.providerKinds;
  const providerSpec = $derived(editor.providerSpec);
  const editorView = $derived(editor.view);
  const busy = $derived(editorView.busy);
  const current = $derived(
    snapshot.data?.provider.id === providerId
      ? snapshot.data.provider
      : undefined
  );
  const loading = $derived(
    providerKinds.isPending ||
      snapshot.isPending ||
      Boolean(snapshot.data && !current)
  );
  const VIEWS = [
    { key: 'settings', label: 'Settings' },
    { key: 'models', label: 'Models' },
    { key: 'revisions', label: 'Revisions' }
  ] as const;
  const view = $derived(
    VIEWS.find((item) => item.key === page.url.searchParams.get('view'))?.key ??
      'settings'
  );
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
  description={current
    ? `Added by ${current.created_by_email ?? 'a removed account'}`
    : undefined}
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
<Tabs
  label="Provider"
  {tabs}
  active={tabs[VIEWS.findIndex((item) => item.key === view)]?.href}
/>
<div class="notices">
  {#if editorView.refreshError}
    <Callout tone="danger">
      The provider change succeeded, but refreshing failed. {editorView.refreshError}
      {#snippet actions()}<button
          class="button button-secondary button-sm"
          type="button"
          disabled={Boolean(busy)}
          onclick={editor.retryRefresh}
        >
          Retry refresh
        </button>{/snippet}
    </Callout>
  {/if}
  {#if editorView.error}<div
      class="inline-problem"
      role="alert"
      tabindex="-1"
      use:focusErrorSummary
    >
      {editorView.error}
      <ProviderValidationIssues issues={editorView.validationIssues} />
    </div>{/if}
  {#if editorView.notice}<Callout tone="success">
      {editorView.notice}
    </Callout>{/if}
  <ConflictNotice
    notice={editorView.concurrentNotice}
    onReload={editor.reload}
    disabled={Boolean(busy)}
  />
  {#if providerKinds.isError}
    <Callout tone="danger">
      Provider capabilities could not be loaded. Configuration editing is
      unavailable until a retry succeeds.
      {#snippet actions()}<button
          class="button button-secondary button-sm"
          type="button"
          onclick={() => providerKinds.refetch()}
        >
          Retry
        </button>{/snippet}
    </Callout>
  {/if}
  {#if snapshot.isError && current && !editorView.refreshError}
    <Callout tone="danger">
      {providerDetailError(snapshot.error)} The last loaded provider remains available
      below.
      {#snippet actions()}<button
          class="button button-secondary button-sm"
          type="button"
          onclick={() => snapshot.refetch()}
        >
          Retry
        </button>{/snippet}
    </Callout>
  {/if}
</div>

{#if loading}
  <Skeleton label="Loading provider…" rows={8} />
{:else if !current}
  <Callout tone="danger">
    {providerDetailError(snapshot.error)}
    {#snippet actions()}<button
        class="button button-secondary button-sm"
        type="button"
        onclick={() => snapshot.refetch()}
      >
        Retry
      </button>{/snippet}
  </Callout>
{:else}
  {#key editorView.explicitReloadEpoch}
    {#if !canManage}<ReadOnlyNote>
        Your role can view this provider but not change, test, or activate it.
      </ReadOnlyNote>{/if}
    {#if current.pending_activation && current.active_revision != null}
      <div class="pending">
        <Callout
          tone="warning"
          title={`Revision ${current.active_revision} remains live`}
        >
          The draft and its selected credential are not serving traffic. Test,
          certify, and activate to replace the live revision in one step.
        </Callout>
      </div>
    {/if}
    {#if view === 'settings'}
      <div class="detail-grid">
        <ProviderConfigurationSection {current} {providerSpec} {editor} />
        <div class="side">
          <ProviderCredentialsSection {current} {providerSpec} {editor} />
          {#key current.id}
            <BillingImportSection provider={current} {canManage} />
          {/key}
        </div>
      </div>
      {#key current.id}
        <ProviderCredentialPool
          provider={current}
          {canManage}
          grant={Boolean(
            providerSpec &&
            requiresGrant(providerSpec, current.configuration.auth_mode)
          )}
          onChanged={editor.refresh}
        />
      {/key}
      {#if current.state === 'draft' && !current.active_revision && access.allows('DELETE /api/v1/providers/{provider_id}')}<ConfirmAction
          danger
          label="Delete unused provider"
          description={`Delete ${current.name} and its draft credentials. Providers referenced by routes or history cannot be deleted`}
          identity={`${current.id}:${current.etag}`}
          disabled={Boolean(busy)}
          run={(requestId) => deleteProvider(current, requestId)}
          done={async () => {
            await queryClient.invalidateQueries({
              queryKey: providerKeys.summaries
            });
            await goto(resolve('providers'));
          }}
        />{/if}
    {:else if view === 'models'}
      <ProviderBulkModels
        provider={current}
        {canManage}
        onChanged={editor.refresh}
      />
      {#key current.id}
        <ProviderModelsSection {current} {editor} />
      {/key}
    {:else}
      {#key current.id}
        <ProviderRevisionsSection {current} {editor} />
      {/key}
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
    display: grid;
    min-width: 0;
    gap: var(--space);
  }

  @media (max-width: 64rem) {
    .detail-grid {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
