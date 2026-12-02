<script lang="ts">
  import { useAction } from '#lib/editing/action.svelte.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import BrandingPanel from './BrandingPanel.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import { sessionKeys } from '#lib/session/sessionKeys.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    listSettings,
    updateSetting,
    type Setting
  } from '#lib/features/settings/api.js';
  import { settingsKeys } from '#lib/features/settings/settingsKeys.js';
  import {
    LIMITS_OUTAGE_POLICIES,
    RETENTION_MAX_DAYS,
    RETENTION_MIN_DAYS,
    validateTraceURLTemplate,
    isLimitsOutagePolicy,
    isRetentionKey
  } from '#lib/features/settings/validation.js';
  import { formatDate, stateLabel, stateTitle } from '#lib/format.js';
  import {
    applyServerFieldErrors,
    errorMessage,
    isEtagMismatch
  } from '#lib/management/http.js';

  type View = 'general' | 'security' | 'retention';
  let { view }: { view: View } = $props();

  const LIMITS_OUTAGE_KEY = 'limits.valkey_unavailable';
  const SIGN_IN_KEYS = ['auth.local_login_enabled', 'auth.mfa_required'];
  const OUTAGE_LABELS: Record<(typeof LIMITS_OUTAGE_POLICIES)[number], string> =
    {
      fail_closed: 'Reject the request',
      fail_open: 'Let the request through without limits'
    };

  const queryClient = useQueryClient();
  const access = useRole();
  const services = useServiceCapabilities();
  const settings = createQuery(() => ({
    queryKey: settingsKeys.all(),
    queryFn: ({ signal }) => listSettings(signal)
  }));

  const drafts = $state<Record<string, { value: string; etag: string }>>({});
  const fieldErrors = $state<Record<string, string>>({});
  const saveAction = useAction<'value'>();
  const savingKey = $derived(saveAction.key);
  let conflictKey = $state('');
  let problem = $state('');

  const viewOf = (key: string): View =>
    SIGN_IN_KEYS.includes(key)
      ? 'security'
      : isRetentionKey(key)
        ? 'retention'
        : 'general';
  const shown = $derived(
    (settings.data ?? []).filter((setting) => viewOf(setting.key) === view)
  );
  const editable = (setting: Setting) =>
    access.can('settings.update') &&
    (!SIGN_IN_KEYS.includes(setting.key) || access.can('users.manage'));
  const valueOf = (setting: Setting) =>
    drafts[setting.key]?.value ?? setting.value;

  function label(key: string) {
    switch (key) {
      case 'trace_url_template':
        return 'Trace URL template';
      case 'auth.local_login_enabled':
        return 'Email and password sign-in';
      case 'auth.mfa_required':
        return 'Require two-factor sign-in';
      case 'budgets.time_zone':
        return 'Budget time zone';
      case LIMITS_OUTAGE_KEY:
        return 'When rate limits can’t be checked';
      case 'retention.audit_days':
        return 'Keep audit log for';
      case 'retention.requests_days':
        return 'Keep request details for';
      case 'retention.usage_days':
        return 'Keep usage details for';
    }
    return stateLabel(key).replace(/^\w/, (character) =>
      character.toUpperCase()
    );
  }

  function help(key: string) {
    switch (key) {
      case 'trace_url_template':
        return 'Use {trace_id} in the HTTPS link to your trace viewer. Leave this empty to show the ID as text.';
      case 'auth.local_login_enabled':
        return 'Members can sign in with a password set in this console. Keep at least one owner able to sign in before turning this off. Only owners can change it.';
      case 'auth.mfa_required':
        return 'Password sign-ins must also use an authenticator app or security key. Single sign-on follows your identity provider instead. Only owners can change it.';
      case 'budgets.time_zone':
        return 'Daily, weekly and monthly budgets reset at midnight in this zone, for example America/New_York. Changing it never resets current spend.';
      case LIMITS_OUTAGE_KEY:
        return services.limitsEnforced
          ? 'Applies to keys with rate or concurrency limits only. Keys with a budget are always rejected. Gateways pick up a change within 15 seconds.'
          : 'Saved for later. Request limits aren’t enforced on this installation yet.';
    }
    if (isRetentionKey(key))
      return services.retentionEnforced
        ? `Older records are deleted. Hourly totals are always kept. Between ${RETENTION_MIN_DAYS} and ${RETENTION_MAX_DAYS} days.`
        : 'Saved for later. Automatic cleanup isn’t enabled on this installation yet.';
    return '';
  }

  function edit(setting: Setting, value: string) {
    drafts[setting.key] = {
      value,
      etag: drafts[setting.key]?.etag ?? setting.etag
    };
  }

  function discard(key: string) {
    delete drafts[key];
    delete fieldErrors[key];
  }

  async function reloadConflict() {
    const result = await settings.refetch();
    if (!result.isSuccess) return;
    discard(conflictKey);
    conflictKey = problem = '';
  }

  async function save(event: SubmitEvent, setting: Setting) {
    event.preventDefault();
    const draft = drafts[setting.key];
    if (!draft || !editable(setting) || savingKey) return;
    problem = '';
    delete fieldErrors[setting.key];
    if (
      setting.key === 'trace_url_template' &&
      !saveAction.check(validateTraceURLTemplate(draft.value))
    ) {
      fieldErrors[setting.key] = saveAction.fieldErrors.value ?? '';
      return;
    }
    await saveAction.run(
      () => updateSetting({ ...setting, etag: draft.etag }, draft.value),
      async (updated, current) => {
        queryClient.setQueryData<Setting[]>(settingsKeys.all(), (current) =>
          current?.map((item) => (item.key === updated.key ? updated : item))
        );
        if (drafts[setting.key]?.value === draft.value)
          delete drafts[setting.key];
        else if (drafts[setting.key])
          drafts[setting.key] = { ...drafts[setting.key], etag: updated.etag };
        if (setting.key === 'auth.local_login_enabled')
          await queryClient.invalidateQueries({
            queryKey: sessionKeys.serviceCapabilities
          });
        if (!current()) return;
        notify(`${label(setting.key)} saved`);
      },
      {
        key: setting.key,
        failure: (cause) => {
          if (isEtagMismatch(cause)) conflictKey = setting.key;
          const fields = applyServerFieldErrors(cause, {
            request: 'value',
            value: 'value'
          });
          if (fields.value) fieldErrors[setting.key] = fields.value;
          else if (!isEtagMismatch(cause)) problem = errorMessage(cause);
          return '';
        }
      }
    );
  }
</script>

<PageTitle title="Settings" />

{#if view === 'general'}<BrandingPanel />{/if}

{#if view === 'security' && services.managementNetworkRestricted}
  <div class="notice">
    <Callout tone="info">
      This console only accepts connections from networks set in the deployment
      configuration. Change that list in the deployment, not here.
    </Callout>
  </div>
{/if}

{#if conflictKey}
  <div class="notice">
    <Callout tone="warning" title="Someone else changed this setting">
      Reload to see their value, then make your change again.
      {#snippet actions()}<button
          class="button button-secondary button-sm"
          type="button"
          onclick={reloadConflict}
        >
          Reload
        </button>{/snippet}
    </Callout>
  </div>
{/if}
{#if problem}<div class="notice">
    <Callout tone="danger">{problem}</Callout>
  </div>{/if}
{#if settings.isRefetchError}<div class="notice">
    <Callout tone="danger" title="Settings didn’t refresh">
      {errorMessage(settings.error)}
      {#snippet actions()}<button
          class="button button-secondary button-sm"
          type="button"
          onclick={() => settings.refetch()}
        >
          Try again
        </button>{/snippet}
    </Callout>
  </div>{/if}

<QueryView
  query={{
    isPending: settings.isPending,
    isError: settings.isLoadingError,
    error: settings.error,
    refetch: settings.refetch
  }}
  loading="Loading settings…"
  errorTitle="Settings didn’t load"
  retryLabel="Try again"
  emptyWhen={shown.length === 0}
>
  {#snippet empty()}<EmptyState title="No settings here yet" />{/snippet}
  <div class="settings card">
    {#each shown as setting (setting.key)}
      {@const id = `setting-${setting.key}`}
      {@const fieldError = fieldErrors[setting.key]}
      {@const dirty = valueOf(setting) !== setting.value}
      <form class="row" onsubmit={(event) => save(event, setting)}>
        <div class="text">
          <label for={id}>{label(setting.key)}</label>
          {#if help(setting.key)}<p id="{id}-help">{help(setting.key)}</p>{/if}
          {#if setting.calendar}
            <ul>
              {#each setting.calendar as window (window.window_kind)}
                <li>
                  {stateTitle(window.window_kind)} budgets use {window.time_zone}
                  until {formatDate(
                    window.ends_at
                  )}{#if window.pending_time_zone}, then {window.pending_time_zone}
                    from {formatDate(window.effective_at)}{/if}
                </li>
              {/each}
            </ul>
          {/if}
          <small>
            Last changed {formatDate(setting.updated_at)} by {setting.updated_by}
          </small>
        </div>
        <div class="control">
          {#if SIGN_IN_KEYS.includes(setting.key)}
            <select
              {id}
              value={valueOf(setting)}
              disabled={!editable(setting)}
              aria-describedby="{id}-help"
              onchange={(event) => edit(setting, event.currentTarget.value)}
            >
              <option value="true">On</option>
              <option value="false">Off</option>
            </select>
          {:else if setting.key === LIMITS_OUTAGE_KEY}
            <select
              {id}
              value={isLimitsOutagePolicy(valueOf(setting))
                ? valueOf(setting)
                : 'fail_closed'}
              disabled={!editable(setting)}
              aria-describedby="{id}-help"
              aria-invalid={fieldError ? 'true' : undefined}
              onchange={(event) => edit(setting, event.currentTarget.value)}
            >
              {#each LIMITS_OUTAGE_POLICIES as policy (policy)}
                <option value={policy}>{OUTAGE_LABELS[policy]}</option>
              {/each}
            </select>
          {:else if isRetentionKey(setting.key)}
            <span class="suffix">
              <input
                {id}
                type="number"
                inputmode="numeric"
                min={RETENTION_MIN_DAYS}
                max={RETENTION_MAX_DAYS}
                step="1"
                value={valueOf(setting)}
                readonly={!editable(setting)}
                aria-describedby="{id}-help"
                aria-invalid={fieldError ? 'true' : undefined}
                oninput={(event) => edit(setting, event.currentTarget.value)}
              />
              <span aria-hidden="true">days</span>
            </span>
          {:else}
            <input
              {id}
              value={valueOf(setting)}
              readonly={!editable(setting)}
              aria-describedby="{id}-help"
              aria-invalid={fieldError ? 'true' : undefined}
              oninput={(event) => edit(setting, event.currentTarget.value)}
            />
          {/if}
          {#if fieldError}<small class="field-error" role="alert">
              {fieldError}
            </small>{/if}
          <div class="actions">
            {#if dirty}
              <button
                class="button button-secondary"
                type="button"
                onclick={() => discard(setting.key)}
              >
                Cancel
              </button>
              <button
                class="button button-primary"
                type="submit"
                disabled={Boolean(savingKey)}
                aria-busy={savingKey === setting.key}
              >
                {savingKey === setting.key ? 'Saving…' : 'Save'}
              </button>
            {/if}
          </div>
        </div>
      </form>
    {/each}
  </div>
  {#if shown.some((setting) => !editable(setting))}
    <ReadOnlyNote>
      Your role can see these settings but not change them.
    </ReadOnlyNote>
  {/if}
</QueryView>

<style>
  .notice,
  .settings {
    margin-top: 1.5rem;
  }

  .row {
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(14rem, 20rem);
    gap: var(--space) 2rem;
    padding: var(--pad-card);
  }

  .row + .row {
    border-top: 1px solid var(--border-hairline);
  }

  label {
    color: var(--foreground);
    font-weight: 500;
  }

  .text p,
  .text li {
    margin-top: 0.35rem;
    color: var(--foreground-subtle);
    font-size: var(--text-body-sm);
  }

  .text small {
    display: block;
    margin-top: 0.5rem;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .control {
    display: grid;
    align-content: start;
    gap: var(--space-tight);
  }

  .suffix {
    display: flex;
    align-items: center;
    gap: var(--space-tight);
    color: var(--foreground-muted);
  }

  .suffix input {
    max-width: 8rem;
  }

  .actions {
    display: flex;
    min-height: var(--control-height);
    justify-content: flex-end;
    gap: var(--space-tight);
  }

  @media (max-width: 64rem), (pointer: coarse) {
    .actions {
      min-height: var(--control-height-touch);
    }
  }

  @media (max-width: 40rem) {
    .row {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
