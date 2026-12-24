<script lang="ts">
  import { untrack } from 'svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import type { CodeAccount, CodePool, CodeRoute } from '#lib/features/code-mode/api.js';
  import type { ResourceEditorProps } from '#lib/features/code-mode/drafts.js';
  import ModelTagInput from '#lib/features/code-mode/ModelTagInput.svelte';
  import { pairedRunnerWarning, type PaidTargetOption } from '#lib/features/code-mode/presentation.js';
  import ResourceEditorForm from '#lib/features/code-mode/ResourceEditorForm.svelte';
  import CodePaidRoutingFields from './CodePaidRoutingFields.svelte';
  import CodePublicationOptIns from './CodePublicationOptIns.svelte';
  import CodeResearchFields from './CodeResearchFields.svelte';
  import CodeRewritingFields from './CodeRewritingFields.svelte';
  import { researchServiceOptions, routeServerFields, translationError } from './routeDraft.js';
  import { RouteEditorState } from './routeEditor.svelte.js';

  let {
    current,
    projectId,
    pools,
    providers = [],
    paid = false,
    accounts,
    allowed,
    onDraftChange,
    onBusyChange,
    onSaved,
    onCancel
  }: ResourceEditorProps<CodeRoute> & {
    pools: CodePool[];
    providers?: PaidTargetOption[];
    paid?: boolean;
    accounts: CodeAccount[];
  } = $props();

  const id = $props.id();
  const translationErrorId = `${id}-translation-error`;
  const editor = new RouteEditorState(
    untrack(() => ({ current, paid })),
    () => ({ projectId, pools, providers, accounts, allowed })
  );
</script>

<ResourceEditorForm
  title="route"
  {allowed}
  validate={editor.validate}
  referenceError={editor.referenceError}
  saveBlocked={editor.loading || !!editor.referenceError}
  persist={editor.saveAndPublish}
  confirmSubmit={editor.confirmPublish}
  serverFields={routeServerFields}
  onEdit={editor.clearPendingPublish}
  submitLabel={editor.pendingPublishRequestId ? 'Retry publish' : 'Save & publish'}
  submittingLabel="Publishing…"
  secondarySubmitLabel={editor.pendingPublishRequestId ? undefined : 'Save draft'}
  persistSecondary={editor.saveDraft}
  {onDraftChange}
  {onBusyChange}
  {onSaved}
  {onCancel}
>
  {#snippet children({ fieldErrors, markDirty })}
    <InputField
      label="Route slug"
      hint={`Clients connect to /code/${editor.draft.slug.trim() || 'your-slug'}`}
      error={fieldErrors.slug}
      full
      bind:value={editor.draft.slug}
      disabled={!!editor.persisted}
      placeholder="team-coding"
    />

    <SelectField
      label="Account pool"
      error={fieldErrors.poolId}
      full
      placeholder="Choose a pool"
      value={editor.draft.poolId}
      options={pools.map((pool) => ({ value: pool.id, label: editor.poolOptionLabel(pool) }))}
      onchange={(event) => {
        editor.selectPool(event.currentTarget.value);
        markDirty();
      }}
    >
      {#if editor.draft.poolId && !pools.some((pool) => pool.id === editor.draft.poolId)}
        <option value={editor.draft.poolId}>{editor.draft.poolId} · current selection</option>
      {/if}
    </SelectField>

    {#if editor.loading}
      <Skeleton label="Loading pool accounts…" rows={2} />
    {/if}

    {#if editor.paired}
      <Callout tone="warning">{pairedRunnerWarning}</Callout>
    {/if}

    {#if editor.hasRunnerWithoutModels}
      <p>
        No supported text models are included in this pool. Check runner access and model approvals. Metered models
        require a paid target.
      </p>
    {/if}

    <ModelTagInput
      label="Exposed models"
      bind:models={editor.draft.models}
      suggestions={editor.poolModelSuggestions}
      suggestionLabel="Available from selected pool"
      hint="Pick from pool or add custom IDs for paid targets."
      error={fieldErrors.models}
      onchange={markDirty}
    />

    <CheckField label="Enabled in next publication" bind:checked={editor.draft.enabled} />

    <Advanced
      label="Protocol translation & compatibility"
      open={editor.draft.translation || editor.draft.codexCLIIdentity || editor.requiresTranslation}
    >
      <FieldError id={translationErrorId} message={editor.requiresTranslation ? translationError : undefined} />
      <CodePublicationOptIns
        bind:translation={editor.draft.translation}
        bind:codexCLIIdentity={editor.draft.codexCLIIdentity}
        hasCodex={editor.hasCodex}
        translationErrorId={editor.requiresTranslation ? translationErrorId : undefined}
      />
    </Advanced>

    {#if editor.showResearchSection}
      <Advanced label="Research tools (Z.ai MCP)" open={editor.draft.research}>
        <CodeResearchFields
          bind:research={editor.draft.research}
          bind:researchAccount={editor.draft.researchAccount}
          bind:researchServices={editor.draft.researchServices}
          researchAccounts={editor.researchAccounts}
          services={researchServiceOptions}
          error={fieldErrors.researchAccount}
        />
      </Advanced>
    {/if}

    <Advanced
      label="Aliases & recovery"
      open={editor.draft.modelRewriting ||
        editor.draft.recoveryAttempts > 0 ||
        !!fieldErrors.aliases ||
        !!fieldErrors.modelPools}
    >
      <CodeRewritingFields
        bind:modelRewriting={editor.draft.modelRewriting}
        bind:aliases={editor.draft.aliases}
        bind:modelPools={editor.draft.modelPools}
        bind:recoveryAttempts={editor.draft.recoveryAttempts}
        models={editor.draft.models}
        aliasError={fieldErrors.aliases}
        poolError={fieldErrors.modelPools}
        onchange={markDirty}
      />
    </Advanced>

    <Advanced label="Paid API targets & fallback" open={editor.draft.paidParticipation || !!fieldErrors.paidTargets}>
      <CodePaidRoutingFields
        bind:paidParticipation={editor.draft.paidParticipation}
        bind:paidTargets={editor.draft.paidTargets}
        bind:paidFallbackTargets={editor.draft.paidFallbackTargets}
        models={editor.draft.models}
        {providers}
        runners={editor.runners}
        recoveryAttempts={editor.draft.recoveryAttempts}
        error={fieldErrors.paidTargets}
      />
    </Advanced>

    <Advanced label="Request limits" open={!!editor.draft.maxBodyBytes || !!fieldErrors.maxBodyBytes}>
      <InputField
        label="Maximum request body (bytes)"
        hint="Can only lower the installation limit."
        error={fieldErrors.maxBodyBytes}
        full
        inputmode="numeric"
        bind:value={editor.draft.maxBodyBytes}
        placeholder="Installation limit"
      />
    </Advanced>
  {/snippet}
</ResourceEditorForm>
