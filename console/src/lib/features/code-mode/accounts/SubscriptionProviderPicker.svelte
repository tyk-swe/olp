<script lang="ts">
  import { resolve } from '$app/paths';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Advanced from '#lib/components/Advanced.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { providerKeys, providerQueries, type ProviderProfile } from '#lib/domain/providers/api.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { createProvider } from '#lib/features/providers/providers.js';
  import { pluginOptionFields } from '#lib/features/providers/configuration/profiles.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    codeSubscriptionProfiles,
    subscriptionPluginProviders,
    subscriptionProfileMeta
  } from '#lib/features/code-mode/inventory.js';
  import { mutationError } from '#lib/features/code-mode/presentation.js';

  const id = $props.id();
  let {
    projectId,
    providerId = $bindable(''),
    guided = false,
    creatingConnection = $bindable(false),
    disabled = false,
    error,
    onSelected
  }: {
    projectId: string;
    providerId: string;
    guided?: boolean;
    creatingConnection?: boolean;
    disabled?: boolean;
    error?: string;
    onSelected?: (info: { providerId: string; profileId?: string; suggestedName?: string }) => void;
  } = $props();

  const access = useRole();
  const client = useQueryClient();
  const createAction = useMutation();
  $effect(() => {
    creatingConnection = createAction.busy;
  });
  const canCreateProvider = $derived(access.allows('POST /api/v1/providers'));

  const providers = createQuery(providerQueries.all);
  const profiles = createQuery(() => ({ ...providerQueries.profiles(), enabled: canCreateProvider }));

  const projectPluginProviders = $derived(subscriptionPluginProviders(providers.data ?? [], projectId));
  const subscriptionProfiles = $derived(codeSubscriptionProfiles(profiles.data ?? []));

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
    subscriptionProfiles.find((profile) => `${profile.id}@${profile.revision}` === selectedProfileKey)
  );
  const optionFields = $derived(pluginOptionFields(chosenProfile));

  function chooseProfile(key: string) {
    selectedProfileKey = key;
    const profile = subscriptionProfiles.find((item) => `${item.id}@${item.revision}` === key);
    const meta = subscriptionProfileMeta(profile?.id);
    newProviderName = meta?.label ?? profile?.label ?? '';
    pluginOptions = {};
  }

  async function createConnection() {
    if (!chosenProfile || createAction.busy) return;
    const missingRequired = optionFields.find((field) => field.required && !pluginOptions[field.name]?.trim());
    if (missingRequired) {
      createAction.check({
        ok: false,
        fieldErrors: {},
        formError: `Enter ${missingRequired.schema.title || missingRequired.name} before creating the connection.`
      });
      return;
    }
    const name = newProviderName.trim() || subscriptionProfileMeta(chosenProfile.id)?.label || chosenProfile.label;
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
        onSelected?.({ providerId: createdId, profileId: chosenProfile.id, suggestedName: name });
      },
      { failure: (cause) => mutationError(cause) }
    );
  }
</script>

<div class="picker">
  {#if !disabled && !guided}
    <p class="section-help">To enroll a paired or managed runner, open Runner providers on Accounts.</p>
  {/if}
  {#if !creating}
    <FormField label="Subscription connection" {error} full>
      {#snippet control(attributes)}
        <div class="select-row">
          <SelectField
            inline
            {...attributes}
            label="Subscription connection"
            placeholder="Choose a connection"
            value={providerId}
            {disabled}
            onchange={(event) => {
              const id = event.currentTarget.value;
              providerId = id;
              const match = projectPluginProviders.find((item) => item.id === id);
              onSelected?.({ providerId: id, suggestedName: match?.name });
            }}
          >
            {#each projectPluginProviders as provider (provider.id)}
              <option value={provider.id}>{provider.name}</option>
            {/each}
            {#if providerId && !projectPluginProviders.some((item) => item.id === providerId)}
              <option value={providerId}>
                {providerId} · current selection
              </option>
            {/if}
          </SelectField>
          {#if canCreateProvider && !disabled}
            <Button
              small
              onclick={() => {
                providerId = '';
                onSelected?.({ providerId: '' });
                creating = true;
              }}
            >
              New connection
            </Button>
          {/if}
        </div>
      {/snippet}
    </FormField>
  {:else}
    <div class="create-box">
      {#if projectPluginProviders.length > 0}
        <Button busy={false} variant="quiet" small disabled={createAction.busy} onclick={() => (creating = false)}>
          Use existing connection
        </Button>
      {/if}
      {#if profiles.isPending}
        <Skeleton label="Loading installed subscription plugins…" rows={2} />
      {:else if profiles.isError}
        <QueryError query={profiles} />
      {:else if !subscriptionProfiles.length}
        <Callout tone="warning" title="No subscription services installed">
          Install and approve the plugin for your subscription in Plugins.
          {#snippet actions()}
            <a class="button button-secondary button-sm" href={resolve('plugins')}> Open Plugins </a>
          {/snippet}
        </Callout>
      {:else}
        <SelectField
          label="Subscription service"
          placeholder="Choose a service"
          full
          value={selectedProfileKey}
          disabled={createAction.busy}
          onchange={(event) => chooseProfile(event.currentTarget.value)}
          options={subscriptionProfiles.map((profile) => ({
            value: `${profile.id}@${profile.revision}`,
            label: subscriptionProfileMeta(profile.id)?.label ?? profile.label
          }))}
        />
        {#if chosenProfile}
          <Advanced label="Connection name" open={!guided || !!createAction.error}>
            <InputField
              label="Connection name"
              full
              type="text"
              bind:value={newProviderName}
              maxlength={100}
              disabled={createAction.busy}
            />
          </Advanced>
          {#each optionFields as field (field.name)}
            <InputField
              label={field.schema.title || field.name}
              hint={field.schema.description}
              full
              type="text"
              value={pluginOptions[field.name] ?? ''}
              required={field.required}
              disabled={createAction.busy}
              oninput={(event) => {
                pluginOptions = { ...pluginOptions, [field.name]: event.currentTarget.value };
              }}
            />
          {/each}
          <FieldError id={`${id}-create-error`} message={createAction.error} />
          <div class="create-actions">
            <Button variant="primary" small busy={createAction.busy} onclick={() => void createConnection()}>
              {createAction.busy ? 'Creating…' : 'Create connection'}
            </Button>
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

  .select-row :global(select) {
    flex: 1 1 auto;
    min-width: 0;
  }

  .create-box {
    display: grid;
    gap: 0.875rem;
  }

  @media (max-width: 32rem) {
    .select-row {
      flex-direction: column;
      align-items: flex-start;
    }
    .select-row :global(select) {
      flex: none;
      width: 100%;
    }
  }

  .create-actions {
    display: flex;
    gap: 0.5rem;
  }
</style>
