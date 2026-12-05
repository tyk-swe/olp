<script lang="ts">
  import { resolve } from '$app/paths';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { providerKeys } from '#lib/domain/providers/providerKeys.js';
  import { providerQueries } from '#lib/domain/providers/queries.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { createProvider } from '#lib/features/providers/providers.js';
  import {
    listProviderProfiles,
    type ProviderProfile
  } from '#lib/features/providers/providerProfiles.js';
  import { pluginOptionFields } from '#lib/features/providers/profiles.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    codeSubscriptionProfiles,
    subscriptionPluginProviders,
    subscriptionProfileMeta
  } from './inventory';
  import { mutationError } from './presentation';

  let {
    projectId,
    providerId = $bindable(''),
    disabled = false,
    error,
    onSelected
  }: {
    projectId: string;
    providerId: string;
    disabled?: boolean;
    error?: string;
    onSelected?: (info: {
      providerId: string;
      profileId?: string;
      suggestedName?: string;
    }) => void;
  } = $props();

  const access = useRole();
  const client = useQueryClient();
  const createAction = useMutation();
  const canCreateProvider = $derived(access.allows('POST /api/v1/providers'));

  const providers = createQuery(providerQueries.all);
  const profiles = createQuery(() => ({
    queryKey: providerKeys.profiles(),
    queryFn: ({ signal }) => listProviderProfiles(signal),
    enabled: canCreateProvider
  }));

  const projectPluginProviders = $derived(
    subscriptionPluginProviders(providers.data ?? [], projectId)
  );
  const subscriptionProfiles = $derived(
    codeSubscriptionProfiles(profiles.data ?? [])
  );

  let creating = $state(false);
  let selectedProfileKey = $state('');
  let newProviderName = $state('');
  let pluginOptions = $state<Record<string, string>>({});

  $effect(() => {
    if (
      !disabled &&
      !providerId &&
      !creating &&
      providers.isSuccess &&
      projectPluginProviders.length === 0 &&
      canCreateProvider
    ) {
      creating = true;
    }
  });

  const chosenProfile = $derived<ProviderProfile | undefined>(
    subscriptionProfiles.find(
      (profile) => `${profile.id}@${profile.revision}` === selectedProfileKey
    )
  );
  const optionFields = $derived(pluginOptionFields(chosenProfile));

  function chooseProfile(key: string) {
    selectedProfileKey = key;
    const profile = subscriptionProfiles.find(
      (item) => `${item.id}@${item.revision}` === key
    );
    const meta = subscriptionProfileMeta(profile?.id);
    if (meta) newProviderName = meta.label;
    pluginOptions = {};
  }

  async function createConnection() {
    if (!chosenProfile || createAction.busy) return;
    const missingRequired = optionFields.find(
      (field) => field.required && !pluginOptions[field.name]?.trim()
    );
    if (missingRequired) {
      createAction.check({
        ok: false,
        fieldErrors: {},
        formError: `Enter ${missingRequired.schema.title || missingRequired.name} before creating the connection.`
      });
      return;
    }
    const name =
      newProviderName.trim() ||
      subscriptionProfileMeta(chosenProfile.id)?.label ||
      chosenProfile.label;
    const cleanedOptions = Object.fromEntries(
      Object.entries(pluginOptions)
        .map(([key, value]) => [key, value.trim()])
        .filter(([, value]) => value !== '')
    );
    const authMode = chosenProfile.authentication[0] ?? 'grant';
    await createAction.submit(
      {
        name,
        project_id: projectId,
        configuration: {
          kind: 'plugin' as const,
          auth_mode: authMode as 'grant',
          profile_id: chosenProfile.id,
          profile_revision: chosenProfile.revision,
          ...(Object.keys(cleanedOptions).length
            ? {
                options: {
                  vendor_id: null,
                  limits: null,
                  credential_headers: [],
                  models: {},
                  shared_token_quotas: [],
                  plugin_options: cleanedOptions
                }
              }
            : {})
        }
      },
      (body, requestId) => createProvider(body, requestId),
      async (createdId) => {
        await client.invalidateQueries({ queryKey: providerKeys.all() });
        providerId = createdId;
        creating = false;
        onSelected?.({
          providerId: createdId,
          profileId: chosenProfile.id,
          suggestedName: name
        });
      },
      { failure: (cause) => mutationError(cause) }
    );
  }
</script>

<div class="picker">
  {#if !creating}
    <FormField
      label="Subscription connection"
      {error}
      hint="Choose an existing subscription plugin connection, or create a new one inline."
      full
    >
      {#snippet control(attributes)}
        <div class="select-row">
          <select
            {...attributes}
            value={providerId}
            {disabled}
            onchange={(event) => {
              const id = event.currentTarget.value;
              providerId = id;
              const match = projectPluginProviders.find(
                (item) => item.id === id
              );
              onSelected?.({
                providerId: id,
                suggestedName: match?.name
              });
            }}
          >
            <option value="">Choose a subscription connection</option>
            {#each projectPluginProviders as provider (provider.id)}
              <option value={provider.id}>{provider.name}</option>
            {/each}
            {#if providerId && !projectPluginProviders.some((item) => item.id === providerId)}
              <option value={providerId}>
                {providerId} · current selection
              </option>
            {/if}
          </select>
          {#if canCreateProvider && !disabled}
            <button
              type="button"
              class="button button-secondary button-sm"
              onclick={() => (creating = true)}
            >
              New connection
            </button>
          {/if}
        </div>
      {/snippet}
    </FormField>
  {:else}
    <div class="create-box">
      <div class="create-head">
        <strong>Connect a subscription</strong>
        {#if projectPluginProviders.length > 0}
          <button
            type="button"
            class="text-button"
            disabled={createAction.busy}
            onclick={() => (creating = false)}
          >
            Use existing connection
          </button>
        {/if}
      </div>
      {#if profiles.isPending}
        <Skeleton label="Loading installed subscription plugins…" rows={2} />
      {:else if profiles.isError}
        <Callout tone="danger">
          Could not load installed subscription plugins.
        </Callout>
      {:else if !subscriptionProfiles.length}
        <Callout tone="warning" title="No subscription plugins installed">
          Install and approve a code-mode plugin such as Codex, Claude, OpenCode
          Go, or GLM Coding Plan first.
          {#snippet actions()}
            <a
              class="button button-secondary button-sm"
              href={resolve('plugins')}
            >
              Open Plugins
            </a>
          {/snippet}
        </Callout>
      {:else}
        <div
          class="profile-grid"
          role="radiogroup"
          aria-label="Subscription service"
        >
          {#each subscriptionProfiles as profile (`${profile.id}@${profile.revision}`)}
            {@const key = `${profile.id}@${profile.revision}`}
            {@const meta = subscriptionProfileMeta(profile.id)}
            <button
              type="button"
              class="profile-card"
              class:selected={selectedProfileKey === key}
              disabled={createAction.busy}
              onclick={() => chooseProfile(key)}
            >
              <span class="profile-title">{meta?.label ?? profile.label}</span>
              <small>{profile.id}</small>
            </button>
          {/each}
        </div>
        {#if chosenProfile}
          <FormField label="Connection name" error={undefined} full>
            {#snippet control(attributes)}
              <input
                {...attributes}
                type="text"
                bind:value={newProviderName}
                maxlength="100"
                disabled={createAction.busy}
              />
            {/snippet}
          </FormField>
          {#each optionFields as field (field.name)}
            <FormField
              label={field.schema.title || field.name}
              hint={field.schema.description}
              error={undefined}
              full
            >
              {#snippet control(attributes)}
                <input
                  {...attributes}
                  type="text"
                  value={pluginOptions[field.name] ?? ''}
                  required={field.required}
                  disabled={createAction.busy}
                  oninput={(event) => {
                    pluginOptions = {
                      ...pluginOptions,
                      [field.name]: event.currentTarget.value
                    };
                  }}
                />
              {/snippet}
            </FormField>
          {/each}
          {#if createAction.error}
            <p class="field-error" role="alert">{createAction.error}</p>
          {/if}
          <div class="create-actions">
            <button
              type="button"
              class="button button-primary button-sm"
              disabled={createAction.busy}
              aria-busy={createAction.busy}
              onclick={() => void createConnection()}
            >
              {createAction.busy ? 'Creating…' : 'Create connection & continue'}
            </button>
          </div>
        {/if}
      {/if}
    </div>
  {/if}
</div>

<style>
  .picker {
    display: grid;
    gap: 0.75rem;
  }

  .select-row {
    display: flex;
    gap: 0.5rem;
    align-items: center;
  }

  .select-row select {
    flex: 1 1 auto;
    min-width: 0;
  }

  .create-box {
    display: grid;
    gap: 0.875rem;
    padding: 0.875rem 1rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface);
  }

  .create-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
  }

  .profile-grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(11rem, 1fr));
    gap: 0.5rem;
  }

  .profile-card {
    display: grid;
    gap: 0.15rem;
    padding: 0.625rem 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-item);
    background: var(--surface-raised);
    text-align: start;
  }

  .profile-card:hover:not(:disabled) {
    background: var(--surface-hover);
  }

  .profile-card.selected {
    border-color: var(--foreground);
    background: var(--surface-hover);
  }

  .profile-title {
    font-weight: 500;
  }

  .profile-card small {
    color: var(--foreground-muted);
    font-family: var(--font-mono);
    font-size: var(--text-caption);
  }

  .create-actions {
    display: flex;
    gap: 0.5rem;
  }
</style>
