<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import ConflictNotice from '#lib/components/ConflictNotice.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import RetrievalBindingFields from './RetrievalBindingFields.svelte';
  import RetrievalBindingList from './RetrievalBindingList.svelte';
  import {
    getRetrievalBinding,
    getRetrievalRevision,
    listRetrievalBindings,
    retireRetrievalBinding,
    saveRetrievalBinding,
    type RetrievalBinding
  } from './api';
  import { buildRetrievalBindingInput } from './lifecycle';
  import { resourceKeys } from './api';
  import {
    retrievalBackendLabels,
    retrievalBindingForm,
    retrievalBindingServerFields,
    type RetrievalBindingField
  } from './retrievalBindingDraft';
  import { useSectionHeaderActions } from './sectionHeader';

  const access = useRole();
  const client = useQueryClient();
  const queryKey = resourceKeys.retrievalBindings();
  const bindings = createQuery(() => ({ queryKey, queryFn: ({ signal }) => listRetrievalBindings(signal) }));
  const writeAction = useMutation<RetrievalBindingField>(() => client.invalidateQueries({ queryKey }));
  const readAction = useAction();
  const canManage = $derived(access.allows('POST /api/v1/retrieval-bindings'));
  const busy = $derived(readAction.busy || writeAction.busy);
  const conflict = $derived(writeAction.conflict);
  const error = $derived(readAction.error || writeAction.error);

  type InspectedRevision = Awaited<ReturnType<typeof getRetrievalRevision>>;

  let current = $state<RetrievalBinding | null>(null);
  let editor = $state(false);
  let draft = $state(retrievalBindingForm(null));
  let revision = $state('');
  let inspected = $state('');
  let inspectedRevision = $state<InspectedRevision | null>(null);
  let panel = $state<HTMLElement>();

  function populate(value: RetrievalBinding | null) {
    current = value;
    draft = retrievalBindingForm(value);
    revision = value?.revision_id ?? '';
    inspected = '';
    inspectedRevision = null;
    writeAction.reset();
    readAction.reset();
    editor = true;
  }

  function close() {
    current = null;
    editor = false;
    inspected = '';
    inspectedRevision = null;
    writeAction.reset();
    readAction.reset();
  }

  async function edit(id?: string) {
    if (busy) return;
    if (!id) {
      populate(null);
      return;
    }
    if (!writeAction.conflict) writeAction.dismiss();
    await readAction.run(
      () => getRetrievalBinding(id),
      (value) => {
        populate(value);
      }
    );
  }

  async function save(event: SubmitEvent) {
    event.preventDefault();
    if (busy || !canManage || conflict) return;
    readAction.reset();
    const checked = buildRetrievalBindingInput(draft);
    if (!writeAction.check(checked)) return focusFormError(panel);
    const observed = current;
    const accepted = await writeAction.submit(
      { action: 'save' as const, observed, input: checked.value },
      (submission, requestId) => saveRetrievalBinding(submission.observed, submission.input, requestId),
      async (saved) => {
        populate(saved);
        notify('Binding revision saved.');
        await client.invalidateQueries({ queryKey });
      },
      { key: 'save', serverFields: retrievalBindingServerFields }
    );
    if (!accepted) await focusFormError(panel);
  }

  async function retire() {
    const observed = current;
    if (!observed || busy || !canManage || conflict) return;
    const confirmed = await confirmAction({
      title: `Retire ${observed.name}?`,
      body: 'Retrieval through this binding stops on the route.',
      confirmLabel: 'Retire binding',
      danger: true
    });
    if (!confirmed || current?.id !== observed.id || busy || !canManage || conflict) return;
    readAction.reset();
    await writeAction.submit(
      { action: 'retire' as const, observed },
      (submission, requestId) => retireRetrievalBinding(submission.observed, requestId),
      async () => {
        close();
        notify('Binding retired.');
        await client.invalidateQueries({ queryKey });
      },
      { key: 'retire' }
    );
  }

  async function inspect() {
    const binding = current;
    const revisionId = revision.trim();
    if (!binding || !revisionId || busy) return;
    if (!writeAction.conflict) writeAction.dismiss();
    await readAction.run(
      () => getRetrievalRevision(binding.id, revisionId),
      (value) => {
        inspectedRevision = value;
        inspected = JSON.stringify(value, null, 2);
      },
      { key: 'inspect' }
    );
  }

  const inSectionLayout = useSectionHeaderActions(headerActions);
</script>

{#snippet headerActions()}
  <Button variant="primary" busy={false} onclick={() => void edit()} disabled={busy || !canManage}>Add binding</Button>
{/snippet}

<section class="card stack-card" aria-labelledby="retrieval-bindings-title" bind:this={panel}>
  <div class="binding-header">
    <div>
      <h2 id="retrieval-bindings-title">Cloud retrieval bindings</h2>
    </div>
    {#if !inSectionLayout}
      <Button busy={false} onclick={() => void edit()} disabled={busy || !canManage}>Add binding</Button>
    {/if}
  </div>
  <RetrievalBindingList {bindings} {busy} {canManage} {edit} />
  {#if editor}
    <form class="stack" onsubmit={save}>
      <h3>{current ? 'Binding revision' : 'New binding'}</h3>
      <fieldset class="stack" disabled={busy || !canManage}>
        <RetrievalBindingFields bind:draft errors={writeAction.fieldErrors} existing={!!current} />
      </fieldset>
      <div class="form-actions is-sticky">
        <Button
          variant="primary"
          type="submit"
          busy={writeAction.key === 'save'}
          disabled={busy || !canManage || conflict}
        >
          Save revision
        </Button>
        {#if current}<Button
            variant="danger"
            busy={writeAction.key === 'retire'}
            onclick={retire}
            disabled={busy || !canManage || conflict}
          >
            Retire binding
          </Button>{/if}
        <Button variant="quiet" onclick={close} disabled={busy}>Close</Button>
      </div>
      {#if conflict && current}
        <ConflictNotice
          notice="conflict"
          onReload={() => {
            if (current) void edit(current.id);
          }}
          disabled={busy}
        />
      {/if}
    </form>
    {#if current}
      <Advanced label="Inspect revision" defer={false}>
        <div class="revision-lookup">
          <InputField label="Revision ID" class="mono" bind:value={revision} disabled={busy} />
          <Button busy={readAction.key === 'inspect'} onclick={inspect} disabled={busy || !revision.trim()}>
            Inspect revision
          </Button>
        </div>
        {#if inspectedRevision}
          <dl class="detail-list revision-metadata">
            <dt>Revision</dt>
            <dd>#{inspectedRevision.revision} · <code class="mono">{inspectedRevision.id}</code></dd>
            <dt>Status</dt>
            <dd>
              <StatusBadge
                label={inspectedRevision.definition.enabled ? 'Enabled' : 'Disabled'}
                tone={inspectedRevision.definition.enabled ? 'success' : 'neutral'}
              />
            </dd>
            <dt>Route</dt>
            <dd>{inspectedRevision.definition.route}</dd>
            <dt>Target ID</dt>
            <dd><code class="mono">{inspectedRevision.definition.target_id}</code></dd>
            <dt>Backend</dt>
            <dd>
              {retrievalBackendLabels[inspectedRevision.definition.backend]} ·
              <code class="mono">{inspectedRevision.definition.backend_resource}</code>
            </dd>
            <dt>API-key grants</dt>
            <dd>
              {inspectedRevision.definition.key_grants.length}
              {inspectedRevision.definition.key_grants.length === 1 ? 'grant' : 'grants'}
            </dd>
          </dl>
        {/if}
        {#if inspected}
          <Advanced label="Raw revision JSON">
            <CodeBlock label="Retrieval binding revision">{inspected}</CodeBlock>
          </Advanced>
        {/if}
      </Advanced>
    {/if}
  {/if}
  {#if busy}<p class="inline-status" role="status">Waiting for the binding operation…</p>{/if}
  <FormErrorSummary message={error} />
</section>

<style>
  .binding-header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space);
  }

  h3 {
    font-weight: 600;
  }

  .revision-lookup {
    display: flex;
    flex-wrap: wrap;
    align-items: end;
    gap: var(--space-tight);
  }

  .revision-lookup > :global(.form-field) {
    flex: 1 1 18rem;
  }
</style>
