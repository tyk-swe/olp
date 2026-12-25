<script lang="ts" generics="Doc extends { etag: string }, Form, Input">
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import Button from '#lib/components/Button.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
  import { projectKeys } from '#lib/domain/projects/api.js';
  import { formProblem, type Validation } from '#lib/editing/validation.js';
  import { untrack, type Component, type Snippet } from 'svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import QueryView from '#lib/components/QueryView.svelte';

  let {
    name,
    savedMessage,
    queryKey,
    fetch,
    save,
    toForm,
    toInput,
    validate,
    fields: Fields,
    prefix,
    projectId,
    editable,
    extra
  }: {
    name: string;
    savedMessage: string;
    queryKey: readonly unknown[];
    fetch: (signal: AbortSignal) => Promise<Doc>;
    save: (etag: string, input: Input) => Promise<Doc>;
    toForm: (doc?: Doc) => Form;
    toInput: (form: Form) => Input;
    validate: (form: Form) => string;
    fields: Component<{ form: Form; prefix: string; disabled?: boolean; projectId?: string }, object, 'form'>;
    prefix?: string;
    projectId?: string;
    editable: boolean;
    extra?: Snippet<[Doc]>;
  } = $props();
  const client = useQueryClient();
  const policy = createQuery(() => ({ queryKey, queryFn: ({ signal }) => fetch(signal) }));
  let form = $state(untrack(() => toForm()));
  let etag = $state('');
  let loaded = $state('');
  const action = useAction();
  const dirty = $derived(Boolean(etag) && editable && JSON.stringify(toInput(form)) !== loaded);
  guardUnsavedChanges(() => dirty, { includeSearch: true });

  function load(value: Doc) {
    form = toForm(value);
    etag = value.etag;
    loaded = JSON.stringify(toInput(form));
  }
  $effect(() => {
    const latest = policy.data;
    if (!latest || latest.etag === etag) return;
    if (!etag || JSON.stringify(toInput(form)) === loaded) load(latest);
    else if (JSON.stringify(toInput(toForm(latest))) === loaded) etag = latest.etag;
  });

  async function reload() {
    const result = await policy.refetch();
    if (!result.isSuccess) return;
    load(result.data);
    action.reset();
  }

  function checkForm(): Validation<Input, never> {
    const problem = validate(form);
    return problem ? formProblem(problem) : { ok: true, value: toInput(form) };
  }

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    if (action.busy || !editable) return;
    const checked = checkForm();
    if (!action.check(checked)) return;
    await action.run(
      () => save(etag, checked.value),
      async (saved) => {
        client.setQueryData(queryKey, saved);
        load(saved);
        await client.invalidateQueries({ queryKey: projectKeys.root });
        notify(savedMessage);
      }
    );
  }
</script>

<section class="card stack-card" aria-label={`Project ${name}`}>
  <QueryView
    query={{
      isPending: policy.isPending,
      isError: policy.isError,
      isRefetchError: policy.isRefetchError,
      error: policy.error,
      refetch: reload
    }}
    loading={`Loading ${name}…`}
    keepOnRefreshError
    retryLabel={`Retry ${name}`}
    compact
  >
    {#if etag}
      <form onsubmit={submit}>
        <Fields bind:form prefix={prefix ?? ''} disabled={action.busy || !editable} {projectId} />
        {#if policy.data && extra}{@render extra(policy.data)}{/if}
        <FormErrorSummary message={action.error} />

        <FormActions sticky submit={editable ? `Save ${name}` : undefined} busyLabel="Saving…" busy={action.busy}>
          <Button variant="quiet" disabled={action.busy} busy={policy.isFetching} onclick={reload}>
            Reload saved policy
          </Button>
        </FormActions>
      </form>
    {/if}
  </QueryView>
</section>

<style>
  form {
    display: grid;
    min-width: 0;
    gap: var(--space);
  }
</style>
