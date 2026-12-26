<script lang="ts">
  import { useAction } from '#lib/editing/action.svelte.js';
  import { handoffFocusOnUnmount } from '#lib/a11y/focusHandoff.js';
  import { guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import BrandingPanel from './BrandingPanel.svelte';
  import Button from '#lib/components/Button.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import { sessionKeys } from '#lib/session/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { listSettings, updateSetting, type Setting } from '#lib/features/settings/api.js';
  import { settingsKeys } from '#lib/features/settings/api.js';
  import {
    LIMITS_OUTAGE_KEY,
    LIMITS_OUTAGE_POLICIES,
    RETENTION_MAX_DAYS,
    RETENTION_MIN_DAYS,
    healthSettingSpec,
    isHealthSettingKey,
    settingHelp,
    settingLabel,
    validateHealthSetting,
    validateTraceURLTemplate,
    isLimitsOutagePolicy,
    isRetentionKey
  } from '#lib/features/settings/validation.js';
  import { formatDate, stateTitle } from '#lib/format.js';
  import { applyServerFieldErrors, errorMessage, isEtagMismatch } from '#lib/management/http.js';

  type View = 'general' | 'security' | 'retention';
  let { view }: { view: View } = $props();

  const SIGN_IN_KEYS = ['auth.local_login_enabled', 'auth.mfa_required'];
  const OUTAGE_LABELS: Record<(typeof LIMITS_OUTAGE_POLICIES)[number], string> = {
    fail_closed: 'Reject the request',
    fail_open: 'Let the request through without limits'
  };

  const queryClient = useQueryClient();
  const access = useRole();
  const services = useServiceCapabilities();
  const settings = createQuery(() => ({ queryKey: settingsKeys.all(), queryFn: ({ signal }) => listSettings(signal) }));

  const drafts = $state<Record<string, { value: string; etag: string }>>({});
  const fieldErrors = $state<Record<string, string>>({});
  const saveAction = useAction<'value'>();
  const savingKey = $derived(saveAction.key);
  let conflictKey = $state('');

  const viewOf = (key: string): View =>
    SIGN_IN_KEYS.includes(key) ? 'security' : isRetentionKey(key) ? 'retention' : 'general';
  const shown = $derived((settings.data ?? []).filter((setting) => viewOf(setting.key) === view));
  const editable = (setting: Setting) =>
    access.allows('PUT /api/v1/settings/{key}') &&
    (!SIGN_IN_KEYS.includes(setting.key) || access.allows('PATCH /api/v1/users/{user_id}'));
  const valueOf = (setting: Setting) => drafts[setting.key]?.value ?? setting.value;
  const hasUnsavedSettings = $derived(
    (settings.data ?? []).some(
      (setting) => drafts[setting.key] !== undefined && drafts[setting.key].value !== setting.value
    )
  );
  guardUnsavedChanges(() => hasUnsavedSettings);

  const label = settingLabel;
  const help = (key: string) => settingHelp(key, services);

  function edit(setting: Setting, value: string) {
    drafts[setting.key] = { value, etag: drafts[setting.key]?.etag ?? setting.etag };
  }

  function discard(key: string) {
    delete drafts[key];
    delete fieldErrors[key];
  }

  async function reloadConflict() {
    const result = await settings.refetch();
    if (!result.isSuccess) return;
    discard(conflictKey);
    conflictKey = '';
    saveAction.reset();
  }

  async function save(event: SubmitEvent, setting: Setting) {
    event.preventDefault();
    const draft = drafts[setting.key];
    if (!draft || !editable(setting) || savingKey) return;
    saveAction.dismiss();
    delete fieldErrors[setting.key];
    if (setting.key === 'trace_url_template' && !saveAction.check(validateTraceURLTemplate(draft.value))) {
      fieldErrors[setting.key] = saveAction.fieldErrors.value ?? '';
      return;
    }
    if (isHealthSettingKey(setting.key) && !saveAction.check(validateHealthSetting(setting.key, draft.value))) {
      fieldErrors[setting.key] = saveAction.fieldErrors.value ?? '';
      return;
    }
    await saveAction.run(
      () => updateSetting({ ...setting, etag: draft.etag }, draft.value),
      async (updated, current) => {
        queryClient.setQueryData<Setting[]>(settingsKeys.all(), (current) =>
          current?.map((item) => (item.key === updated.key ? updated : item))
        );
        if (drafts[setting.key]?.value === draft.value) delete drafts[setting.key];
        else if (drafts[setting.key]) drafts[setting.key] = { ...drafts[setting.key], etag: updated.etag };
        if (setting.key === 'auth.local_login_enabled')
          await queryClient.invalidateQueries({ queryKey: sessionKeys.serviceCapabilities });
        if (!current()) return;
        notify(`${label(setting.key)} saved`);
      },
      {
        key: setting.key,
        failure: (cause) => {
          if (isEtagMismatch(cause)) {
            conflictKey = setting.key;
            return '';
          }
          const fields = applyServerFieldErrors(cause, { request: 'value', value: 'value' });
          if (fields.value) {
            fieldErrors[setting.key] = fields.value;
            return '';
          }
          return errorMessage(cause);
        }
      }
    );
  }
</script>

{#if view === 'general'}<BrandingPanel />{/if}

{#if view === 'security' && services.managementNetworkRestricted}
  <div class="notice">
    <Callout tone="info">Console access is restricted to networks set in deployment config.</Callout>
  </div>
{/if}

{#if conflictKey}
  <div class="notice">
    <Callout tone="warning" title="Someone else changed this setting">
      Reload to see their value, then make your change again.
      {#snippet actions()}<Button small onclick={reloadConflict}>Reload</Button>{/snippet}
    </Callout>
  </div>
{/if}
{#if saveAction.error}<div class="notice"><FormErrorSummary message={saveAction.error} /></div>{/if}
{#if settings.isRefetchError}<div class="notice">
    <QueryError
      query={settings}
      title="Settings didn’t refresh"
      message={errorMessage(settings.error)}
      retryLabel="Try again"
    />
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
  {#snippet empty()}
    <EmptyState title="No settings here yet">
      No configurable installation settings are available in this view.
    </EmptyState>
  {/snippet}
  <div class="settings card">
    {#each shown as setting (setting.key)}
      {@const id = `setting-${setting.key}`}
      {@const fieldError = fieldErrors[setting.key]}
      {@const dirty = valueOf(setting) !== setting.value}
      {@const healthSpec = healthSettingSpec(setting.key)}
      <form class="row" novalidate onsubmit={(event) => save(event, setting)}>
        <div class="text">
          <label for={id}>{label(setting.key)}</label>
          {#if help(setting.key)}<p id="{id}-help">{help(setting.key)}</p>{/if}
          {#if setting.calendar}
            <ul>
              {#each setting.calendar as window (window.window_kind)}
                <li>
                  {stateTitle(window.window_kind)} budgets use {window.time_zone}
                  until {formatDate(window.ends_at)}{#if window.pending_time_zone}, then {window.pending_time_zone}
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
            <SelectField
              inline
              {id}
              label={label(setting.key)}
              value={valueOf(setting)}
              disabled={!editable(setting)}
              aria-describedby="{id}-help"
              onchange={(event) => edit(setting, event.currentTarget.value)}
              options={[
                { value: 'true', label: 'On' },
                { value: 'false', label: 'Off' }
              ]}
            />
          {:else if setting.key === LIMITS_OUTAGE_KEY}
            <SelectField
              inline
              {id}
              label={label(setting.key)}
              value={isLimitsOutagePolicy(valueOf(setting)) ? valueOf(setting) : 'fail_closed'}
              disabled={!editable(setting)}
              aria-describedby="{id}-help"
              aria-invalid={fieldError ? 'true' : undefined}
              onchange={(event) => edit(setting, event.currentTarget.value)}
              options={LIMITS_OUTAGE_POLICIES.map((policy) => ({ value: policy, label: OUTAGE_LABELS[policy] }))}
            />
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
                aria-describedby={fieldError ? `${id}-help ${id}-error` : `${id}-help`}
                aria-invalid={fieldError ? 'true' : undefined}
                oninput={(event) => edit(setting, event.currentTarget.value)}
              />
              <span aria-hidden="true">days</span>
            </span>
          {:else if healthSpec}
            <span class="suffix">
              <input
                {id}
                type="number"
                inputmode="numeric"
                min={healthSpec.min}
                max={healthSpec.max}
                step="1"
                value={valueOf(setting)}
                readonly={!editable(setting)}
                aria-describedby={fieldError ? `${id}-help ${id}-error` : `${id}-help`}
                aria-invalid={fieldError ? 'true' : undefined}
                oninput={(event) => edit(setting, event.currentTarget.value)}
              />
              <span aria-hidden="true">{healthSpec.unit}</span>
            </span>
          {:else}
            <input
              {id}
              value={valueOf(setting)}
              readonly={!editable(setting)}
              aria-describedby={fieldError ? `${id}-help ${id}-error` : `${id}-help`}
              aria-invalid={fieldError ? 'true' : undefined}
              oninput={(event) => edit(setting, event.currentTarget.value)}
            />
          {/if}
          <FieldError id={`${id}-error`} message={fieldError} />
          <div class="actions">
            {#if dirty}
              <div class="action-buttons" use:handoffFocusOnUnmount={{ target: () => document.getElementById(id) }}>
                <Button aria-label={`Cancel changes to ${setting.key}`} onclick={() => discard(setting.key)}>
                  Cancel
                </Button>
                <Button
                  type="submit"
                  variant="primary"
                  busy={savingKey === setting.key}
                  disabled={Boolean(savingKey) && savingKey !== setting.key}
                  aria-label={`${savingKey === setting.key ? 'Saving' : 'Save'} ${setting.key}`}
                >
                  {savingKey === setting.key ? 'Saving…' : 'Save'}
                </Button>
              </div>
            {/if}
          </div>
        </div>
      </form>
    {/each}
  </div>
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

  .actions,
  .action-buttons {
    display: flex;
    gap: var(--space-tight);
  }

  .actions {
    min-height: var(--control-height);
    justify-content: flex-end;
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
