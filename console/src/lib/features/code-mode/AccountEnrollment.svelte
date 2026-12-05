<script lang="ts">
  import { onDestroy } from 'svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Advanced from '#lib/components/Advanced.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { getProvider } from '#lib/domain/providers/api.js';
  import { providerKeys } from '#lib/domain/providers/providerKeys.js';
  import { providerQueries } from '#lib/domain/providers/queries.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { parseJson } from '#lib/editing/json.js';
  import GrantEnrollmentPanel from '#lib/features/providers/GrantEnrollmentPanel.svelte';
  import { GrantEnrollmentState } from '#lib/features/providers/grantEnrollment.svelte.js';
  import { importSubscriptionCredentials } from '#lib/features/providers/grants.js';
  import { requiresGrant } from '#lib/features/providers/providerKindSpec.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { readTextFile } from './inventory';

  let {
    providerId,
    allowed,
    compact = false,
    onComplete,
    onBusyChange
  }: {
    providerId: string;
    allowed: boolean;
    compact?: boolean;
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
          file: 'auth.json',
          pathHint: '~/.codex/auth.json'
        } as const)
      : provider.data?.configuration.profile_id === 'claude-subscription'
        ? ({
            id: 'claude-subscription',
            name: 'Claude',
            file: '.credentials.json',
            pathHint: '~/.claude/.credentials.json'
          } as const)
        : provider.data?.configuration.profile_id === 'antigravity-subscription'
          ? ({
              id: 'antigravity-subscription',
              name: 'Antigravity',
              file: 'migration JSON',
              pathHint: 'Antigravity migration JSON'
            } as const)
          : null
  );

  const access = useRole();
  const principal = access.user?.id;
  const importAction = useAction();
  const grantAction = useAction();
  const error = $derived(importAction.error || grantAction.error);
  let importInput = $state('');

  let importActive = true;
  onDestroy(() => {
    importActive = false;
    onBusyChange(false);
  });

  const grant = new GrantEnrollmentState({
    reportTransientErrors: true,
    allowed: () => allowed && access.user?.id === principal,
    error: (message) => {
      importAction.dismiss();
      if (message) grantAction.check(formProblem(message));
      else grantAction.dismiss();
    },
    completed: async (result, { secret }) => {
      onComplete(result.credential_id);
      notify(
        secret &&
          provider.data?.configuration.profile_id !== 'antigravity-subscription'
          ? 'Subscription key enrolled and selected.'
          : 'Subscription grant enrolled and selected.'
      );
      await Promise.all([
        client.invalidateQueries(
          { queryKey: providerKeys.credentials(providerId) },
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

  async function loadFile(event: Event) {
    const input = event.currentTarget as HTMLInputElement;
    const file = input.files?.[0];
    input.value = '';
    if (!file) return;
    importAction.dismiss();
    grantAction.dismiss();
    const result = await readTextFile(file);
    if (!result.ok) {
      importAction.check(formProblem(result.error));
      return;
    }
    importInput = result.text;
  }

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
    grantAction.dismiss();
    const parsed = parseJson(credentials);
    if (!parsed.ok) {
      importAction.check(
        formProblem(`Provide valid ${selectedImport.file} JSON.`)
      );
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
        notify(
          'Credentials imported and selected. Stop using the original local file because OLP now owns token refresh.'
        );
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
            ? `Could not import ${selectedImport.name} credentials. Check the JSON format and account, or sign in directly above.`
            : ''
      }
    );
  }
</script>

{#snippet controls()}
  <div class="enrollment">
    {#if error}<p class="inline-problem" role="alert">{error}</p>{/if}
    {#if provider.isPending || kinds.isPending}
      <Skeleton label="Loading sign-in options…" rows={2} />
    {:else if provider.isError || kinds.isError}
      <Callout tone="danger">
        Could not load sign-in options.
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
      {#if error}
        <button
          class="button button-secondary button-sm"
          type="button"
          disabled={!!grant.busy || !allowed}
          onclick={() => grant.poll()}
        >
          Check authorization again
        </button>
      {/if}
    {:else}
      <div class="primary-enroll">
        <button
          class="button button-secondary"
          type="button"
          disabled={!enrollmentAllowed ||
            !supported ||
            !!grant.busy ||
            importAction.busy}
          onclick={() => {
            if (provider.data) {
              void grant.start(provider.data);
            }
          }}
        >
          {grant.busy ? 'Starting…' : 'Sign in / enroll subscription'}
        </button>
        <small class="muted">
          Upstream credentials stay encrypted in OLP. Developers only receive an
          OLP key.
        </small>
      </div>
      {#if supported && importProfile}
        <Advanced label={`Or import ${importProfile.file} once`}>
          <div class="import-box">
            <div class="file-row">
              <label
                class="button button-secondary button-sm"
                for="subscription-credential-file"
              >
                Load {importProfile.file}
              </label>
              <input
                id="subscription-credential-file"
                class="sr-only"
                type="file"
                accept=".json,application/json"
                disabled={!enrollmentAllowed ||
                  !!grant.busy ||
                  importAction.busy}
                onchange={(event) => void loadFile(event)}
              />
              <small class="muted">
                Usually at <code>{importProfile.pathHint}</code>
              </small>
            </div>
            <div class="form-field">
              <label for="subscription-credential-import">
                {importProfile.file} contents
              </label>
              <textarea
                id="subscription-credential-import"
                aria-label={`${importProfile.name} ${importProfile.file}`}
                autocomplete="off"
                spellcheck="false"
                rows="4"
                placeholder={`Paste ${importProfile.file} JSON here, or load the file above`}
                bind:value={importInput}
                disabled={!enrollmentAllowed ||
                  !!grant.busy ||
                  importAction.busy}></textarea>
              <small>
                One-time migration: OLP encrypts the tokens and owns refresh
                afterward. Stop using the local file after import.
              </small>
            </div>
            <button
              class="button button-secondary button-sm"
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
          </div>
        </Advanced>
      {/if}
      {#if provider.data && !supported && !kinds.isPending}
        <p class="section-help">
          This provider does not support subscription grant enrollment. Choose a
          code-mode plugin provider.
        </p>
      {/if}
    {/if}
  </div>
{/snippet}

{#if compact && !grant.enrollment && !error}
  <Advanced label="Enroll or import a different credential">
    {@render controls()}
  </Advanced>
{:else}
  {@render controls()}
{/if}

<style>
  .enrollment {
    display: grid;
    gap: 0.75rem;
    padding: 0.875rem 1rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface);
  }

  .primary-enroll {
    display: grid;
    gap: 0.35rem;
    justify-items: start;
  }

  .import-box {
    display: grid;
    gap: 0.75rem;
    justify-items: start;
  }

  .import-box .form-field {
    width: 100%;
  }

  .file-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.625rem;
  }

  .muted {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  textarea {
    font-family: var(--font-mono);
    font-size: var(--text-control-sm);
  }
</style>
