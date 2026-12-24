<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import NotificationDestinationTest from './NotificationDestinationTest.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import QueryView from '#lib/components/QueryView.svelte';
  import NotificationDestinationDialog from './NotificationDestinationDialog.svelte';
  import {
    notificationQueries,
    createDestination,
    deleteDestination,
    updateDestination,
    type Destination
  } from './api';
  import { canChangeNotification, destinationLabels, isChat, secretRequired } from './presentation';
  import {
    createDestinationInput,
    destinationRowServerFields,
    editDestinationDraft,
    newDestinationDraft,
    validateDestinationChange,
    type DestinationDraft,
    type DestinationField
  } from './destinationDraft';
  const queryClient = useQueryClient();
  let {
    canManage,
    installationWide,
    canDelete
  }: { canManage: boolean; installationWide: boolean; canDelete: boolean } = $props();
  const canChange = (destination: Destination) =>
    canChangeNotification(destination.project_id, { project: canManage, installation: installationWide });
  let creating = $state(false);
  const create = useMutation();
  const edit = useAction<DestinationField>();
  const toggle = useAction();
  const problem = $derived(create.error || edit.error || toggle.error);
  const destinations = createQuery(notificationQueries.destinations);
  function submitDestination(draft: DestinationDraft) {
    if (!canManage) return Promise.resolve(false);
    return create.submit(
      createDestinationInput(draft),
      createDestination,
      async () => {
        creating = false;
        notify('Destination created');
        await queryClient.invalidateQueries({ queryKey: notificationQueries.root }, { throwOnError: true });
      },
      { acceptPrefix: 'Destination created, but refreshing failed.', fallback: 'The destination could not be created.' }
    );
  }

  let editDraft = $state<DestinationDraft>(newDestinationDraft('webhook'));
  let editDestination = $state.raw<Destination | null>(null);
  let editDestSecret = $state('');
  let editDestClear = $state(false);
  let table = $state<HTMLTableElement>();

  function startDestEdit(destination: Destination) {
    if (edit.busy || !canChange(destination)) return;
    editDestination = destination;
    editDraft = editDestinationDraft(destination);
    editDestSecret = '';
    editDestClear = false;
    edit.reset();
  }

  async function saveDestination(destination: Destination) {
    if (!canChange(destination) || edit.busy || !editDraft.name.trim() || !editDraft.url.trim()) return;
    const current = editDestination;
    if (!current || current.id !== destination.id) return;
    const checked = validateDestinationChange(editDraft, editDestSecret, editDestClear);
    if (!edit.check(checked)) return focusTable();
    const saved = await edit.run(
      () => updateDestination(current, checked.value),
      async () => {
        editDestination = null;
        editDestSecret = '';
        notify('Destination updated.');
        await queryClient.invalidateQueries({ queryKey: notificationQueries.root }, { throwOnError: true });
      },
      {
        acceptPrefix: 'Destination updated, but refreshing failed.',
        fallback: 'The destination could not be updated.',
        serverFields: destinationRowServerFields
      }
    );
    if (!saved) await focusTable();
  }

  async function focusTable() {
    if (table) await focusFormError(table);
  }

  async function toggleDestination(destination: Destination) {
    if (!canChange(destination)) return;
    await toggle.run(
      () => updateDestination(destination, { enabled: !destination.enabled }),
      () => queryClient.invalidateQueries({ queryKey: notificationQueries.root }),
      { key: destination.id, failure: (cause) => errorMessage(cause, 'The destination could not be updated.') }
    );
  }
</script>

{#if problem && !creating}<Callout tone="danger">{problem}</Callout>{/if}

{#if canManage}<div class="toolbar">
    <div class="page-actions">
      <Button
        variant="primary"
        onclick={() => {
          create.dismiss();
          creating = true;
        }}
      >
        New destination
      </Button>
    </div>
  </div>{/if}
{#if creating}
  <NotificationDestinationDialog
    busy={create.busy}
    error={problem}
    {canManage}
    {installationWide}
    onClose={() => (creating = false)}
    onSubmit={submitDestination}
  />
{/if}

<QueryView
  query={destinations}
  loading="Loading destinations…"
  updating={destinations.isFetching}
  failure="Destinations are unavailable."
  emptyWhen={!(destinations.data ?? []).length}
>
  {#snippet empty()}
    <EmptyState title="No destinations yet">
      Create a webhook, email, or chat destination to receive alert notifications.
      {#snippet action()}
        {#if canManage}
          <Button
            variant="primary"
            onclick={() => {
              create.dismiss();
              creating = true;
            }}
          >
            New destination
          </Button>
        {/if}
      {/snippet}
    </EmptyState>
  {/snippet}
  <ScrollTable label="Notification destinations" busy={destinations.isFetching}>
    <table class="data-table" bind:this={table}>
      <caption class="sr-only">Notification destinations</caption>
      <thead>
        <tr>
          <th scope="col">Name</th><th scope="col">Type</th><th scope="col"> URL </th><th scope="col">Project</th><th
            scope="col"
          >
            Secret
          </th><th scope="col"> Enabled </th>{#if canManage || installationWide}<th scope="col">
              <span class="sr-only">Actions</span>
            </th>{/if}
        </tr>
      </thead>
      <tbody>
        {#each destinations.data ?? [] as destination (destination.id)}
          {#if editDestination?.id === destination.id}
            <tr>
              <td>
                <InputField
                  compact
                  label="Destination name"
                  error={edit.fieldErrors.name}
                  bind:value={editDraft.name}
                  disabled={edit.busy}
                  required
                />
              </td><td>
                {destinationLabels[destination.type ?? 'webhook']}
              </td><td>
                <InputField
                  compact
                  label="Destination URL"
                  type="url"
                  error={edit.fieldErrors.url}
                  bind:value={editDraft.url}
                  disabled={edit.busy}
                  required
                />
              </td><td>
                {destination.project_name ?? 'Installation-wide'}
              </td><td>
                <InputField
                  compact
                  label="Replacement secret"
                  error={edit.fieldErrors.secret}
                  bind:value={editDestSecret}
                  disabled={edit.busy}
                  placeholder={isChat(destination.type ?? 'webhook')
                    ? 'New tokenized webhook URL'
                    : destination.type === 'pagerduty'
                      ? 'New routing key'
                      : destination.type === 'email'
                        ? '{"username":"…","password":"…"}'
                        : 'Keep current'}
                />{#if !secretRequired(destination.type ?? 'webhook') || !destination.enabled}<label
                    class="check-field clear-credential"
                  >
                    <input type="checkbox" bind:checked={editDestClear} disabled={edit.busy} />Clear credential
                  </label>{/if}
                {#if editDraft.type === 'email'}<div class="form-grid email-fields">
                    <InputField
                      compact
                      label="From address"
                      bind:value={editDraft.from}
                      disabled={edit.busy}
                      placeholder="alerts@example.com"
                    />
                    <TextareaField
                      compact
                      label="To addresses (one per line)"
                      bind:value={editDraft.to}
                      disabled={edit.busy}
                      rows={2}
                      placeholder="One address per line"
                    />
                    <InputField
                      compact
                      label="Subject prefix"
                      bind:value={editDraft.subjectPrefix}
                      disabled={edit.busy}
                      placeholder="Subject prefix"
                    />
                    <InputField
                      compact
                      label="CA certificate"
                      bind:value={editDraft.caCertificate}
                      disabled={edit.busy}
                      placeholder="CA certificate (PEM)"
                    />
                  </div>{/if}
              </td><td>{destination.enabled ? 'Yes' : 'No'}</td><td>
                <div class="row-actions">
                  <Button variant="primary" small busy={edit.busy} onclick={() => saveDestination(destination)}>
                    {edit.busy ? 'Saving…' : 'Save'}
                  </Button><Button
                    variant="quiet"
                    small
                    disabled={edit.busy}
                    onclick={() => {
                      editDestination = null;
                      editDestSecret = '';
                    }}
                  >
                    Cancel
                  </Button>
                </div>
              </td>
            </tr>
          {:else}
            <tr>
              <td><strong>{destination.name}</strong></td><td>
                {destinationLabels[destination.type ?? 'webhook']}
              </td><td><span class="mono">{destination.url}</span></td><td>
                {destination.project_name ?? 'Installation-wide'}
              </td><td>
                {destination.secret_configured ? 'Configured' : '—'}
              </td><td>
                {destination.enabled ? 'Yes' : 'No'}
              </td>{#if canManage || installationWide}<td>
                  {#if canChange(destination)}<div class="row-actions">
                      <Button
                        variant="quiet"
                        small
                        busy={false}
                        disabled={edit.busy}
                        onclick={() => startDestEdit(destination)}
                      >
                        Edit
                      </Button><Button
                        variant="quiet"
                        small
                        busy={toggle.key === destination.id}
                        disabled={toggle.busy}
                        onclick={() => toggleDestination(destination)}
                      >
                        {destination.enabled ? 'Disable' : 'Enable'}
                      </Button>
                      {#if destination.enabled && (destination.type == null || destination.type === 'webhook' || destination.type === 'email')}
                        <NotificationDestinationTest {destination} />
                      {/if}
                      {#if canDelete}<ConfirmAction
                          small
                          danger
                          label="Delete destination"
                          description={`Delete ${destination.name}. Referenced resources cannot be deleted.`}
                          identity={`${destination.id}:${destination.etag}`}
                          run={(requestId) => deleteDestination(destination, requestId)}
                          done={async () => {
                            await queryClient.invalidateQueries({ queryKey: notificationQueries.root });
                          }}
                        />{/if}
                    </div>{/if}
                </td>{/if}
            </tr>
          {/if}
        {/each}
      </tbody>
    </table>
  </ScrollTable>
</QueryView>

<style>
  .clear-credential {
    margin-top: var(--space-tight);
  }

  .email-fields {
    margin-top: var(--space-tight);
    gap: var(--space-tight);
    min-width: 18rem;
  }
</style>
