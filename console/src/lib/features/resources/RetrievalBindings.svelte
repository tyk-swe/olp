<script lang="ts">
  import ConflictNotice from '#lib/components/ConflictNotice.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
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
  import { resourceKeys } from './resourceKeys';
  import {
    retrievalBindingForm,
    retrievalBindingServerFields,
    validateRetrievalBinding,
    type RetrievalBindingField
  } from './retrievalBindingDraft';

  const access = useRole();
  const client = useQueryClient();
  const queryKey = resourceKeys.retrievalBindings();
  const bindings = createQuery(() => ({
    queryKey,
    queryFn: ({ signal }) => listRetrievalBindings(signal)
  }));
  const writeAction = useMutation<RetrievalBindingField>(() =>
    client.invalidateQueries({ queryKey })
  );
  const readAction = useAction();
  const canManage = $derived(access.allows('POST /api/v1/retrieval-bindings'));
  const busy = $derived(readAction.busy || writeAction.busy);
  const conflict = $derived(writeAction.conflict);
  const error = $derived(readAction.error || writeAction.error);

  let current = $state<RetrievalBinding | null>(null);
  let editor = $state(false);
  let draft = $state(retrievalBindingForm(null));
  let revision = $state('');
  let inspected = $state('');
  let panel = $state<HTMLElement>();

  usePrincipalLifetime(() => {
    current = null;
    editor = false;
    inspected = '';
  });

  function populate(value: RetrievalBinding | null) {
    current = value;
    draft = retrievalBindingForm(value);
    revision = value?.revision_id ?? '';
    inspected = '';
    writeAction.reset();
    readAction.reset();
    editor = true;
  }

  function close() {
    current = null;
    editor = false;
    inspected = '';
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

  async function focusProblem() {
    if (panel) await focusFormError(panel);
  }

  async function save(event: SubmitEvent) {
    event.preventDefault();
    if (busy || !canManage || conflict) return;
    readAction.reset();
    const checked = validateRetrievalBinding(draft);
    if (!writeAction.check(checked)) return focusProblem();
    const observed = current;
    const accepted = await writeAction.submit(
      { action: 'save' as const, observed, input: checked.value },
      (submission, requestId) =>
        saveRetrievalBinding(submission.observed, submission.input, requestId),
      async (saved) => {
        populate(saved);
        notify('Binding revision saved.');
        await client.invalidateQueries({ queryKey });
      },
      { serverFields: retrievalBindingServerFields }
    );
    if (!accepted) await focusProblem();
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
    if (
      !confirmed ||
      current?.id !== observed.id ||
      busy ||
      !canManage ||
      conflict
    )
      return;
    readAction.reset();
    await writeAction.submit(
      { action: 'retire' as const, observed },
      (submission, requestId) =>
        retireRetrievalBinding(submission.observed, requestId),
      async () => {
        close();
        notify('Binding retired.');
        await client.invalidateQueries({ queryKey });
      }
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
        inspected = JSON.stringify(value, null, 2);
      }
    );
  }
</script>

<section
  class="card stack-card"
  aria-labelledby="retrieval-bindings-title"
  bind:this={panel}
>
  <div class="binding-header">
    <div>
      <h2 id="retrieval-bindings-title">Cloud retrieval bindings</h2>
      <p class="section-help">
        Grant selected keys query access to a Knowledge Base, RAG corpus or
        search index.
      </p>
    </div>
    <button
      class="button button-secondary"
      type="button"
      onclick={() => void edit()}
      disabled={busy || !canManage}
    >
      Add binding
    </button>
  </div>
  <RetrievalBindingList {bindings} {busy} {edit} />
  {#if editor}
    <form onsubmit={save}>
      <h3>{current ? 'Binding revision' : 'New binding'}</h3>
      <fieldset disabled={busy || !canManage}>
        <RetrievalBindingFields
          bind:draft
          errors={writeAction.fieldErrors}
          existing={!!current}
        />
      </fieldset>
      <div class="form-actions is-sticky">
        <button
          class="button button-primary"
          type="submit"
          aria-busy={writeAction.busy}
          disabled={busy || !canManage || conflict}
        >
          Save revision
        </button>
        {#if current}<button
            class="button button-danger"
            type="button"
            onclick={retire}
            disabled={busy || !canManage || conflict}
          >
            Retire binding
          </button>{/if}
        <button
          class="button button-quiet"
          type="button"
          onclick={close}
          disabled={busy}
        >
          Close
        </button>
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
    {#if current}<div class="revision-lookup">
        <FormField label="Revision ID" error={undefined}>
          {#snippet control(attributes)}
            <input
              {...attributes}
              class="mono"
              bind:value={revision}
              disabled={busy}
            />
          {/snippet}
        </FormField>
        <button
          class="button button-secondary"
          type="button"
          onclick={inspect}
          disabled={busy || !revision.trim()}
        >
          Inspect revision
        </button>
      </div>{/if}
  {/if}
  {#if busy}<p class="inline-status" role="status">
      Waiting for the binding operation…
    </p>{/if}
  {#if error}<p
      class="inline-problem"
      role="alert"
      tabindex="-1"
      data-error-summary
    >
      {error}
    </p>{/if}
  {#if inspected}
    <!-- svelte-ignore a11y_no_noninteractive_tabindex (Keyboard focus enables scrolling the complete revision.) -->
    <pre
      class="code-block"
      aria-label="Retrieval binding revision"
      tabindex="0">{inspected}</pre>
  {/if}
</section>

<style>
  form,
  fieldset {
    display: grid;
    gap: var(--space);
  }

  .binding-header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space);
  }

  fieldset {
    min-width: 0;
    margin: 0;
    padding: 0;
    border: 0;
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
