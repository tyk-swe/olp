<script lang="ts">
  import { untrack } from 'svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import FormField from '#lib/components/FormField.svelte';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import { listCredentials, createCredential, deleteCredential } from './api';
  import { validateCredential } from './credentialDraft';
  import { guardrailKeys } from '#lib/domain/guardrails/guardrailKeys.js';
  let {
    projects,
    projectID = '',
    oncreated = () => {}
  }: {
    projects: readonly { id: string; name: string }[];
    projectID?: string;
    oncreated?: (id: string) => void;
  } = $props();
  const id = $props.id();
  const draft = $state({
    project: untrack(() => projectID),
    name: '',
    secret: ''
  });
  const access = useRole();
  const action = useMutation<'secret'>();
  const errors = $derived(action.fieldErrors);
  const client = useQueryClient();
  const credentials = createQuery(() => ({
    queryKey: guardrailKeys.credentials(),
    queryFn: ({ signal }) => listCredentials(signal)
  }));
  const visibleCredentials = $derived(
    (credentials.data ?? []).filter(
      (value) => !projectID || value.project_id === projectID
    )
  );
  const capture = usePrincipalLifetime(() => {
    draft.secret = '';
  });
  async function submit(
    event: SubmitEvent & { currentTarget: HTMLFormElement }
  ) {
    event.preventDefault();
    const form = event.currentTarget;
    const current = capture();
    const checked = validateCredential(draft);
    if (!action.check(checked)) return focusFormError(form);
    const accepted = await action.submit(
      checked.value,
      createCredential,
      async (created) => {
        draft.secret = '';
        await client.invalidateQueries({
          queryKey: guardrailKeys.credentials()
        });
        if (current()) oncreated(created.id);
      }
    );
    if (!accepted) await focusFormError(form);
  }
</script>

<section class="section" aria-labelledby="{id}-heading">
  <h2 id="{id}-heading">Guardrail credentials</h2>
  <p class="section-help">
    A replacement is a new named credential. Save and activate new definition
    and policy revisions, then replace their attachments. Existing revisions
    keep their credentials.
  </p>
  <QueryView
    query={credentials}
    loading="Loading credentials…"
    compact
    emptyWhen={!visibleCredentials.length}
  >
    {#snippet empty()}<EmptyState title="No guardrail credentials yet" />
    {/snippet}
    <ScrollTable label="Guardrail credentials" busy={credentials.isFetching}>
      <table class="data-table">
        <caption class="sr-only">Guardrail credentials</caption>
        <thead>
          <tr>
            <th scope="col">Credential</th>
            <th scope="col">Project</th>
            <th scope="col">Actions</th>
          </tr>
        </thead>
        <tbody>
          {#each visibleCredentials as value (value.id)}
            <tr>
              <td>
                <strong>{value.name}</strong><br /><code>{value.id}</code>
              </td>
              <td>
                {projects.find((item) => item.id === value.project_id)?.name ??
                  value.project_id}
              </td>
              <td>
                <div class="page-actions">
                  {#if access.allows('DELETE /api/v1/guardrail-credentials/{credential_id}')}
                    <ConfirmAction
                      small
                      danger
                      label="Delete unused credential"
                      description={`Delete ${value.name} and its sealed secret. Credentials referenced by retained revisions cannot be deleted.`}
                      identity={value.id}
                      run={(requestId) => deleteCredential(value, requestId)}
                      done={async () => {
                        await credentials.refetch();
                      }}
                    />
                  {/if}
                </div>
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </ScrollTable>
  </QueryView>
  {#if access.allows('POST /api/v1/guardrail-credentials')}
    <form class="card form-card" onsubmit={submit}>
      <FormField label="Project" error={undefined}>
        {#snippet control(attributes)}
          <select
            {...attributes}
            required
            bind:value={draft.project}
            disabled={Boolean(projectID)}
          >
            <option value="">
              Choose project
            </option>{#each projects as item (item.id)}<option value={item.id}>
                {item.name}
              </option>{/each}
          </select>
        {/snippet}
      </FormField>
      <FormField label="New credential name" error={undefined}>
        {#snippet control(attributes)}
          <input {...attributes} required bind:value={draft.name} />
        {/snippet}
      </FormField>
      <FormField label="Secret fields as JSON" error={errors.secret} full>
        {#snippet control(attributes)}
          <textarea
            {...attributes}
            class="mono"
            required
            autocomplete="off"
            spellcheck="false"
            bind:value={draft.secret}></textarea>
        {/snippet}
      </FormField>
      <div class="page-actions">
        <button
          class={['button', projectID ? 'button-secondary' : 'button-primary']}
          disabled={action.busy}
          aria-busy={action.busy || undefined}
        >
          Create credential
        </button>
      </div>
      {#if action.error}<p
          class="inline-problem"
          role="alert"
          tabindex="-1"
          data-error-summary
        >
          {action.error}
        </p>{/if}
    </form>
  {/if}
</section>
