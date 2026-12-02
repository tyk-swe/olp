<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { confirmDiscardChanges } from '#lib/editing/unsavedChanges.js';
  import { errorMessage } from '#lib/management/http.js';
  import type {
    CodeAccount,
    CodePool,
    CodeRoute
  } from '#lib/features/code-mode/api.js';
  import AccountDetailDialog from './AccountDetailDialog.svelte';
  import ClientSetupDialog from './ClientSetupDialog.svelte';
  import type { CodeDirectory } from './inventory';
  import type { CodeEditing, PaidTargetOption } from './presentation';
  import ResourceEditor from './ResourceEditor.svelte';
  import RouteRevisions from './RouteRevisions.svelte';

  let {
    editing,
    editorTitle,
    editorDirty,
    projectId,
    allowed,
    refsData,
    refsError,
    providers,
    directory,
    connectRoute,
    revisionsRoute,
    inspectedAccount,
    gatewayURL,
    onGatewayURLChange,
    onDraftChange,
    onRetryRefs,
    onSaved,
    onCloseEditor,
    onCloseConnect,
    onCloseRevisions,
    onCloseInspect
  }: {
    editing: CodeEditing | null;
    editorTitle: string;
    editorDirty: boolean;
    projectId: string;
    allowed: boolean;
    refsData:
      | { accounts: CodeAccount[]; pools: CodePool[]; routes: CodeRoute[] }
      | undefined;
    refsError: unknown;
    providers: PaidTargetOption[];
    directory: CodeDirectory;
    connectRoute: CodeRoute | null;
    revisionsRoute: CodeRoute | null;
    inspectedAccount: CodeAccount | null;
    gatewayURL: string;
    onGatewayURLChange: (value: string) => void;
    onDraftChange: (dirty: boolean) => void;
    onRetryRefs: () => void;
    onSaved: () => Promise<void>;
    onCloseEditor: () => void;
    onCloseConnect: () => void;
    onCloseRevisions: () => void;
    onCloseInspect: () => void;
  } = $props();

  let editorBusy = $state(false);
</script>

{#if editing}
  <Dialog
    title={editorTitle}
    placement="side"
    size={editing.kind === 'routes' ? 'wide' : 'normal'}
    busy={editorBusy}
    canClose={() => !editorBusy && confirmDiscardChanges(editorDirty)}
    onClose={() => {
      editorBusy = false;
      onCloseEditor();
    }}
  >
    {#if refsError}
      <Callout tone="danger">
        {errorMessage(refsError)}
        {#snippet actions()}
          <button
            class="button button-secondary button-sm"
            type="button"
            onclick={onRetryRefs}
          >
            Retry choices
          </button>
        {/snippet}
      </Callout>
    {/if}
    {#if refsData}
      {#key editing}
        <ResourceEditor
          {editing}
          {projectId}
          {allowed}
          {onDraftChange}
          onBusyChange={(busy) => (editorBusy = busy)}
          accounts={refsData.accounts}
          pools={refsData.pools}
          routes={refsData.routes}
          {providers}
          {onSaved}
          onCancel={onCloseEditor}
        />
      {/key}
    {:else if !refsError}
      <Skeleton label="Loading editor choices…" rows={3} />
    {/if}
  </Dialog>
{/if}

{#if connectRoute}
  <ClientSetupDialog
    route={connectRoute}
    {gatewayURL}
    {onGatewayURLChange}
    onClose={onCloseConnect}
  />
{/if}

{#if revisionsRoute}
  <Dialog
    title={`Revisions · /code/${revisionsRoute.slug}`}
    placement="side"
    onClose={onCloseRevisions}
  >
    <RouteRevisions id={revisionsRoute.id} {directory} />
  </Dialog>
{/if}

{#if inspectedAccount}
  <AccountDetailDialog
    account={inspectedAccount}
    {directory}
    onClose={onCloseInspect}
  />
{/if}
