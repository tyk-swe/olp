<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import KeyValueField from '#lib/components/KeyValueField.svelte';
  import Menu from '#lib/components/Menu.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { SECRETS } from '#lib/copy/glossary.js';
  import SelectField from '#lib/components/SelectField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { untrack } from 'svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { guardrailKeys } from '#lib/domain/guardrails/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { captureResult } from '#lib/editing/result.js';
  import type { Validation } from '#lib/editing/validation.js';
  import { errorMessage } from '#lib/management/http.js';
  import { nativeObject } from '#lib/nativeJson.js';
  import { parseManagementJSON } from '#lib/management/nativeResponse.js';
  import { createCredential, deleteCredential, listCredentials } from './api';

  type CredentialDraft = { project: string; name: string; secret: string };

  const objectRequired = 'Enter a credential JSON object';

  function validateCredential(draft: CredentialDraft): Validation<Parameters<typeof createCredential>[0], 'secret'> {
    const parsed = captureResult(() => parseManagementJSON(draft.secret));
    if (parsed.ok && nativeObject(parsed.value))
      return { ok: true, value: { name: draft.name, project_id: draft.project, credential: parsed.value } };
    const secret = parsed.ok ? objectRequired : errorMessage(parsed.error, objectRequired);
    return { ok: false, fieldErrors: { secret } };
  }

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
  const draft = $state({ project: untrack(() => projectID), name: '', secret: '' });
  const access = useRole();
  const action = useMutation<'secret'>();
  const client = useQueryClient();
  const credentials = createQuery(() => ({
    queryKey: guardrailKeys.credentials(),
    queryFn: ({ signal }) => listCredentials(signal)
  }));
  const visibleCredentials = $derived(
    (credentials.data ?? []).filter((value) => !projectID || value.project_id === projectID)
  );
  const capture = usePrincipalLifetime(() => {
    draft.secret = '';
  });

  async function copyCredentialId(credentialId: string) {
    try {
      // eslint-disable-next-line console-ux/no-direct-clipboard-write -- inside a popover Menu that closes on click; announces via notify() toast live region instead of CopyButton.
      await navigator.clipboard.writeText(credentialId);
      notify('Credential ID copied');
    } catch {
      notify('Copy failed. Select the text and copy it.');
    }
  }

  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    const current = capture();
    const checked = validateCredential(draft);
    if (!action.check(checked)) return focusFormError(form);
    const accepted = await action.submit(checked.value, createCredential, async (created) => {
      draft.secret = '';
      await client.invalidateQueries({ queryKey: guardrailKeys.credentials() });
      if (current()) oncreated(created.id);
    });
    if (!accepted) await focusFormError(form);
  }
</script>

<section class="section" aria-labelledby="{id}-heading">
  <h2 id="{id}-heading">Guardrail credentials</h2>
  <QueryTable
    query={credentials}
    rows={visibleCredentials}
    key={(value) => value.id}
    label="Guardrail credentials"
    loading="Loading credentials…"
    caption="Guardrail credentials"
    updating={false}
    compact
    filtering={Boolean(projectID)}
    itemLabel={['credential', 'credentials']}
    emptyTitle="No guardrail credentials yet"
    emptyText="Create an encrypted guardrail credential below to authenticate external guardrail services."
    columns={['Credential', 'Project', { label: 'Actions', hidden: true }]}
  >
    {#snippet row(value)}
      <td><strong>{value.name}</strong></td>
      <td>{projects.find((item) => item.id === value.project_id)?.name ?? value.project_id}</td>
      <td>
        <div class="row-actions">
          {#if access.allows('DELETE /api/v1/guardrail-credentials/{credential_id}')}
            <ConfirmAction
              small
              danger
              label="Delete unused credential"
              description={`Delete ${value.name} and its ${SECRETS.encryptedSecretNoun}. Credentials referenced by retained revisions cannot be deleted.`}
              identity={value.id}
              run={(requestId) => deleteCredential(value, requestId)}
              done={async () => {
                await credentials.refetch();
              }}
            />
          {/if}
          <Menu label={`Actions for ${value.name}`}>
            <button type="button" onclick={() => copyCredentialId(value.id)}>Copy ID</button>
          </Menu>
        </div>
      </td>
    {/snippet}
  </QueryTable>
  {#if access.allows('POST /api/v1/guardrail-credentials')}
    <form class="card form-card" onsubmit={submit}>
      <SelectField
        label="Project"
        required
        disabled={Boolean(projectID)}
        placeholder="Choose project"
        options={projects.map((item) => ({ value: item.id, label: item.name }))}
        bind:value={draft.project}
      />
      <InputField label="New credential name" required bind:value={draft.name} />
      <KeyValueField
        label="Secret fields"
        jsonLabel="Secret fields as JSON"
        secret
        full
        required
        keyPlaceholder="api_key"
        valuePlaceholder="Enter secret value"
        template={'{\n  "api_key": ""\n}'}
        error={action.fieldErrors.secret}
        bind:value={draft.secret}
      />
      <div class="page-actions">
        <Button type="submit" variant={projectID ? 'secondary' : 'primary'} busy={action.busy}>
          Create credential
        </Button>
      </div>
      <FormErrorSummary message={action.error} />
    </form>
  {/if}
</section>
