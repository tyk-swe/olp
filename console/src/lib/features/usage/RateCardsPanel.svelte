<script lang="ts">
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import Button from '#lib/components/Button.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { holdsIncompleteDateTime } from '#lib/editing/dateInput.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
  import { notify } from '#lib/components/toasts.svelte.js';
  import CursorPagination from '#lib/components/CursorPagination.svelte';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import { cursorPaginationProps, emptyCursorHistory } from '#lib/listing/pagination.js';
  import { formatDate } from '#lib/format.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { organizationQueries } from '#lib/domain/organizations/queries.js';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { providerQueries } from '#lib/domain/providers/queries.js';
  import {
    createRateCard,
    createRateCardRevision,
    type RateCardOwnerKind,
    listRateCards,
    type RateCard
  } from '#lib/features/usage/rateCards.js';
  import { rateCardKeys } from '#lib/features/usage/discountKeys.js';
  import RateCardRevisionForm from './RateCardRevisionForm.svelte';
  import {
    emptyRateCardRevisionDraft,
    rateCardOwnerServerFields,
    rateCardRevisionServerFields,
    validateRateCardOwner,
    validateRateCardRevision,
    type RateCardOwnerDraft,
    type RateCardOwnerField,
    type RateCardRevisionField
  } from './rateCardDraft';

  const create = useMutation<RateCardOwnerField>();
  const publish = useMutation<RateCardRevisionField>();
  const queryClient = useQueryClient();
  const access = useRole();
  const canEdit = $derived(access.allows('POST /api/v1/rate-cards'));

  const ownerKindLabels: Record<RateCardOwnerKind, string> = {
    installation: 'Installation',
    organization: 'Organization',
    project: 'Project'
  };

  const ownerDraft = $state<RateCardOwnerDraft>({ kind: 'installation', organization: '', project: '' });
  const pagination = $state(emptyCursorHistory());

  // The revision form edits one card at a time.
  let publishCardId = $state('');
  let revisionDraft = $state(emptyRateCardRevisionDraft());

  const organizations = createQuery(() => ({ ...organizationQueries.all(), enabled: canEdit }));
  const projects = createQuery(() => ({ ...projectQueries.memberships(), enabled: canEdit }));
  const providerKinds = createQuery(() => ({ ...providerQueries.kinds(), enabled: canEdit }));
  const providerVendors = createQuery(() => ({ ...providerQueries.vendors(), enabled: canEdit }));

  const cards = createQuery(() => {
    const cursor = pagination.cursor;
    return {
      queryKey: rateCardKeys.page(cursor),
      queryFn: ({ signal }) => listRateCards(cursor, signal),
      placeholderData: keepPreviousData
    };
  });

  const revisionFormShown = $derived(cards.isSuccess && cards.data.items.some(({ id }) => id === publishCardId));
  const unseenPublishError = $derived(
    revisionFormShown ? '' : [publish.error, ...Object.values(publish.fieldErrors)].filter(Boolean).join(' ')
  );

  function ownerText(card: RateCard): string {
    const owner = card.owner;
    if (owner.kind === 'project') return `Project ${owner.project ?? owner.project_id}`;
    if (owner.kind === 'organization') return `Organization ${owner.organization ?? owner.organization_id}`;
    return 'Installation';
  }

  async function addCard(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    if (!canEdit || create.busy) return;
    const checked = validateRateCardOwner($state.snapshot(ownerDraft));
    if (!create.check(checked)) return focusFormError(form);
    const accepted = await create.submit(
      checked.value,
      (input, requestId) => createRateCard(input, requestId),
      async () => {
        notify('Rate card created. Publish a revision to charge with it.');
        await queryClient.invalidateQueries({ queryKey: rateCardKeys.all });
      },
      { serverFields: rateCardOwnerServerFields(checked.value.kind) }
    );
    if (!accepted) await focusFormError(form);
  }

  async function publishRevision(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    if (!canEdit || publish.busy || !publishCardId) return;
    const checked = validateRateCardRevision($state.snapshot(revisionDraft), holdsIncompleteDateTime(form));
    if (!publish.check(checked)) return focusFormError(form);
    const accepted = await publish.submit(
      { cardId: publishCardId, revision: checked.value },
      ({ cardId, revision }, requestId) => createRateCardRevision(cardId, revision, requestId),
      async () => {
        notify('Revision published. New usage will charge under it.');
        publishCardId = '';
        revisionDraft = { ...revisionDraft, markup: '', rows: [] };
        await queryClient.invalidateQueries({ queryKey: rateCardKeys.all });
      },
      { serverFields: rateCardRevisionServerFields }
    );
    if (!accepted) await focusFormError(form);
  }

  function startPublish(card: RateCard) {
    revisionDraft = emptyRateCardRevisionDraft();
    publishCardId = publishCardId === card.id ? '' : card.id;
    create.dismiss();
    publish.dismiss();
  }
</script>

<section aria-labelledby="rate-cards-title">
  <h2 class="sr-only" id="rate-cards-title">Consumer charge terms</h2>
  <p class="section-help">
    Each card charges its owner's consumers a markup on provider cost, or explicit rates. A project card wins over its
    organization's card, which wins over the installation's card.
  </p>
  {#if !canEdit}<ReadOnlyNote>Your role can view rate cards but not publish them.</ReadOnlyNote>{/if}
  <FormErrorSummary message={unseenPublishError} />
  <form class="card stack-card" novalidate onsubmit={addCard}>
    <div class="form-grid">
      <SelectField
        label="Owner kind"
        error={create.fieldErrors.kind}
        options={ownerKindLabels}
        disabled={!canEdit}
        bind:value={ownerDraft.kind}
      />
      {#if ownerDraft.kind === 'organization'}
        <SelectField
          label="Organization"
          error={create.fieldErrors.organization}
          placeholder="Choose an organization"
          options={(organizations.data ?? []).map((org) => ({ value: org.id, label: org.name }))}
          disabled={!canEdit}
          bind:value={ownerDraft.organization}
        />
      {:else if ownerDraft.kind === 'project'}
        <SelectField
          label="Project"
          error={create.fieldErrors.project}
          placeholder="Choose a project"
          options={(projects.data ?? []).map((project) => ({ value: project.id, label: project.name }))}
          disabled={!canEdit}
          bind:value={ownerDraft.project}
        />
      {/if}
    </div>
    <FormErrorSummary message={create.error} />
    <Button type="submit" variant="primary" busy={create.busy} disabled={!canEdit}>
      {create.busy ? 'Creating…' : 'Create card'}
    </Button>
  </form>
  <QueryView
    query={cards}
    loading="Loading rate cards…"
    retryLabel="Try again"
    updating={cards.isPlaceholderData}
    emptyWhen={!cards.isPlaceholderData && !cards.data?.items.length && pagination.history.length === 0}
  >
    {#snippet empty()}
      <EmptyState title="No rate cards yet">
        A rate card sets what consumers are charged, separate from what the provider costs you.
      </EmptyState>
    {/snippet}
    <ScrollTable label="Rate cards" busy={cards.isPlaceholderData}>
      <table class="data-table">
        <caption class="sr-only">Rate cards by owner</caption>
        <thead>
          <tr>
            <th scope="col">Owner</th><th scope="col">Revisions</th><th scope="col"> Created </th><th scope="col">
              Actions
            </th>
          </tr>
        </thead>
        <tbody>
          {#each cards.data?.items ?? [] as card (card.id)}<tr>
              <td>{ownerText(card)}</td>
              <td>
                <ul>
                  {#each card.revisions ?? [] as revision (revision.id)}<li>
                      Revision {revision.revision}, ×{revision.markup} from {formatDate(revision.effective_at)}
                    </li>{/each}
                </ul>
                {#if (card.revisions ?? []).length === 0}—{/if}
              </td>
              <td>{formatDate(card.created_at)}</td>
              <td>
                <Button
                  small
                  disabled={!canEdit || publish.busy || cards.isPlaceholderData}
                  onclick={() => startPublish(card)}
                >
                  {publishCardId === card.id ? 'Close' : 'Publish revision'}
                </Button>
              </td>
            </tr>
            {#if publishCardId === card.id}
              <tr>
                <td colspan="4">
                  <RateCardRevisionForm
                    bind:draft={revisionDraft}
                    canEdit={canEdit && !cards.isPlaceholderData}
                    busy={publish.busy}
                    error={publish.error}
                    fieldErrors={publish.fieldErrors}
                    onRemovePrice={publish.dismiss}
                    kinds={providerKinds.data ?? []}
                    vendors={providerVendors.data ?? []}
                    onSubmit={publishRevision}
                  />
                </td>
              </tr>
            {/if}
          {/each}
        </tbody>
      </table>
    </ScrollTable>
    <CursorPagination
      {...cursorPaginationProps(pagination, cards.isPlaceholderData ? null : cards.data?.nextCursor)}
      label="Rate card pages"
    />
  </QueryView>
</section>
