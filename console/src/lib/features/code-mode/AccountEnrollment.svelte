<script lang="ts">
  import { useAction } from '#lib/editing/action.svelte.js';
  import { parseJson } from '#lib/editing/json.js';
  import Callout from '#lib/components/Callout.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { onDestroy } from 'svelte';
  import {
    importSubscriptionCredentials,
    requiresGrant,
    GrantEnrollmentState,
    GrantEnrollmentPanel
  } from '#lib/features/providers/index.js';
  import { getProvider } from '#lib/domain/providers/api.js';
  import { providerKeys } from '#lib/domain/providers/providerKeys.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { providerQueries } from '#lib/domain/providers/queries.js';

  let {
    providerId,
    allowed,
    onComplete,
    onBusyChange
  }: {
    providerId: string;
    allowed: boolean;
    onComplete: (credentialId: string) => void;
    onBusyChange: (busy: boolean) => void;
  } = $props();
  const client = useQueryClient();
  const provider = createQuery(() => ({
    queryKey: providerKeys.detail(providerId),
    queryFn: ({ signal }) => getProvider(providerId, signal),
    enabled: !!providerId
  }));
  const kinds = createQuery(providerQueries.kinds);
  const spec = $derived(
    kinds.data?.find((item) => item.kind === provider.data?.configuration.kind)
  );
  const supported = $derived(
    !!provider.data &&
      !!spec &&
      requiresGrant(spec, provider.data.configuration.auth_mode)
  );
  const importProfile = $derived(
    provider.data?.configuration.profile_id === 'codex-subscription'
      ? ({
          id: 'codex-subscription',
          name: 'Codex',
          file: 'Codex auth.json'
        } as const)
      : provider.data?.configuration.profile_id === 'claude-subscription'
        ? ({
            id: 'claude-subscription',
            name: 'Claude',
            file: 'Claude .credentials.json'
          } as const)
        : provider.data?.configuration.profile_id === 'antigravity-subscription'
          ? ({
              id: 'antigravity-subscription',
              name: 'Antigravity',
              file: 'Antigravity migration JSON'
            } as const)
          : null
  );
  const access = useRole();
  const principal = access.user?.id;
  const importAction = useAction();
  let error = $state('');
  let notice = $state('');
  let importInput = $state('');

  let importActive = true;
  onDestroy(() => {
    importActive = false;
  });
  const grant = new GrantEnrollmentState({
    reportTransientErrors: true,
    allowed: () => allowed && access.user?.id === principal,
    error: (message) => (error = message),
    completed: async (result, { secret }) => {
      // The credential write succeeded independently of subsequent refresh.
      onComplete(result.credential_id);
      notice =
        secret &&
        provider.data?.configuration.profile_id !== 'antigravity-subscription'
          ? 'Key enrolled. Save the account to associate this credential. Enrollment did not test the key or inference.'
          : 'Grant enrolled. Save the account to associate this credential. Enrollment did not test inference.';
      await Promise.all([
        client.invalidateQueries(
          {
            queryKey: providerKeys.credentials(providerId)
          },
          { throwOnError: true }
        ),
        client.invalidateQueries(
          { queryKey: providerKeys.detail(providerId) },
          { throwOnError: true }
        )
      ]);
    }
  });
  const enrollmentAllowed = $derived(allowed && access.user?.id === principal);
  $effect(() =>
    onBusyChange(!!grant.busy || !!grant.enrollment || importAction.busy)
  );
  $effect(() => {
    if (!enrollmentAllowed) importInput = '';
  });

  async function importCredentials() {
    const selectedImport = importProfile;
    if (
      !enrollmentAllowed ||
      importAction.busy ||
      grant.busy ||
      !provider.data ||
      !selectedImport
    )
      return;
    const credentials = importInput;
    importInput = '';
    error = '';
    notice = '';
    const parsed = parseJson(credentials);
    if (!parsed.ok) {
      error = `Paste valid ${selectedImport.file} JSON.`;
      return;
    }
    await importAction.run(
      () =>
        importSubscriptionCredentials(
          provider.data,
          credentials,
          selectedImport.id
        ),
      async (completion, current) => {
        if (!importActive || !enrollmentAllowed || !current()) return;
        onComplete(completion.credential_id);
        notice =
          'Credentials imported. OLP owns refresh. Stop using the original local credentials. Inference has not been tested.';
        await Promise.all([
          client.invalidateQueries({
            queryKey: providerKeys.credentials(providerId)
          }),
          client.invalidateQueries({
            queryKey: providerKeys.detail(providerId)
          })
        ]);
      },
      {
        failure: () =>
          importActive && enrollmentAllowed
            ? `Could not import ${selectedImport.name} credentials. Check the supported format and account, then sign in again before retrying.`
            : ''
      }
    );
    error = importAction.error;
  }
</script>

<div class="enrollment">
  <p class="section-help">
    Sign in with a device code for Codex or the browser for Claude, or paste an
    API key for OpenCode Go and the coding plans. Upstream credentials stay in
    OLP and developers get only an OLP key.
  </p>
  {#if error}<p class="inline-problem" role="alert">{error}</p>{/if}
  {#if notice}<Callout tone="success">{notice}</Callout>{/if}
  {#if provider.isPending || kinds.isPending}
    <Skeleton label="Loading grant capabilities…" rows={2} />
  {:else if provider.isError || kinds.isError}
    <Callout tone="danger">
      Could not load grant capabilities.
      {#snippet actions()}
        <button
          class="button button-secondary button-sm"
          type="button"
          onclick={() => {
            void provider.refetch();
            void kinds.refetch();
          }}
        >
          Retry
        </button>
      {/snippet}
    </Callout>
  {:else if grant.enrollment}
    <GrantEnrollmentPanel
      profileId={provider.data?.configuration.profile_id}
      enrollment={grant.enrollment}
      bind:input={grant.input}
      busy={grant.busy}
      onContinue={() => grant.continue()}
      onPoll={() => grant.poll()}
      onCancel={() => grant.cancel()}
    />
    {#if error}<button
        class="button button-secondary"
        type="button"
        disabled={!!grant.busy || !allowed}
        onclick={() => grant.poll()}
      >
        Check authorization again
      </button>{/if}
  {:else}
    <button
      class="button button-secondary"
      type="button"
      disabled={!enrollmentAllowed ||
        !supported ||
        !!grant.busy ||
        importAction.busy}
      onclick={() => {
        if (provider.data) {
          notice = '';
          void grant.start(provider.data);
        }
      }}
    >
      {grant.busy ? 'Starting…' : 'Enroll subscription account'}
    </button>
    {#if supported && importProfile}
      <div class="form-field">
        <label for="subscription-credential-import">
          Import {importProfile.name} credentials once
        </label>
        <input
          type="password"
          id="subscription-credential-import"
          aria-label={importProfile.file}
          autocomplete="off"
          spellcheck="false"
          bind:value={importInput}
          disabled={!enrollmentAllowed || !!grant.busy || importAction.busy}
        />
        <small>
          {#if importProfile.id === 'antigravity-subscription'}
            Paste migration JSON with type "antigravity", access_token,
            refresh_token, client_id and client_secret for the original OAuth
            client. The client_id must match this provider. Raw IDE stores and
            credentials missing the original client authorization are
            unsupported.
          {:else}
            Paste the contents of {importProfile.file} with subscription tokens.
          {/if}
          OLP owns refresh after import. This does not synchronize local files.
        </small>
      </div>
      <button
        class="button button-secondary"
        type="button"
        aria-busy={importAction.busy}
        disabled={!enrollmentAllowed ||
          !!grant.busy ||
          importAction.busy ||
          !importInput.trim()}
        onclick={() => void importCredentials()}
      >
        {importAction.busy
          ? 'Importing…'
          : `Import ${importProfile.name} credentials`}
      </button>
    {/if}
    {#if provider.data && !supported && !kinds.isPending}<p
        class="section-help"
      >
        A supported grant authentication mode must be configured on this
        provider first.
      </p>{/if}
  {/if}
</div>

<style>
  .enrollment {
    display: grid;
    gap: var(--space);
    padding-top: var(--space);
    border-top: 1px solid var(--border-hairline);
  }
  .enrollment > .button {
    justify-self: start;
  }
</style>
