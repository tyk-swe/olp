<script lang="ts">
  import Dialog from '#lib/components/Dialog.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import KeyValueField from '#lib/components/KeyValueField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { FIELDS, SECRETS, SECTION_COPY } from '#lib/copy/glossary.js';
  import { untrack } from 'svelte';
  import { useQueryClient } from '@tanstack/svelte-query';
  import type { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { hasChanges } from '#lib/editing/unsavedChanges.js';
  import ProjectScopeField from '#lib/domain/projects/ProjectScopeField.svelte';
  import { type ProjectMembership } from '#lib/domain/projects/api.js';
  import { projectOptions, routeSlugOptions } from '#lib/domain/options.js';
  import { createExportSink, updateExportSink, type ExportSink } from './api';
  import { exportSinkDraft, validateExportSink, type ExportSinkField } from './exportSinkDraft';
  import { observabilityKeys } from './api';
  import {
    isSinkType,
    sinkOutcomeLabels,
    sinkStreamOptions,
    sinkTypeFormats,
    sinkTypeLabels,
    type SinkOutcome
  } from './presentation';
  import { changeSinkDelivery, toggleSinkStream } from './sinkSettings';
  import StripeMeterFields from './StripeMeterFields.svelte';

  let {
    action,
    editingSink,
    canManageInstallation,
    memberships,
    canMutate,
    onClose,
    saved
  }: {
    action: ReturnType<typeof useMutation<ExportSinkField>>;
    editingSink: ExportSink | null;
    canManageInstallation: boolean;
    memberships: ProjectMembership[];
    canMutate: (project: string | null | undefined) => boolean;
    onClose: () => void;
    saved: (updated: boolean) => void;
  } = $props();

  const id = $props.id();
  const streamsErrorId = `${id}-streams-error`;
  const client = useQueryClient();
  const initial = exportSinkDraft(untrack(() => editingSink));
  const draft = $state(exportSinkDraft(untrack(() => editingSink)));
  const dirty = $derived(hasChanges(initial, $state.snapshot(draft)));
  const typeOptions = (Object.keys(sinkTypeFormats) as ExportSink['type'][]).map((value) => ({
    value,
    label: sinkTypeLabels[value] ?? value
  }));
  const outcomeOptions = (Object.entries(sinkOutcomeLabels) as [SinkOutcome, string][]).map(([value, label]) => ({
    value,
    label
  }));
  const costBasisOptions = [
    { value: 'cost', label: 'Provider cost' },
    { value: 'charge', label: 'Charge' }
  ] as const;
  const streamLock = $derived(
    draft.delivery.format === 'cloudevents' || draft.delivery.format === 'stripe'
      ? ['metering']
      : draft.delivery.format === 'csv_gzip'
        ? ['focus']
        : null
  );
  const focusVisible = $derived(draft.delivery.format === 'csv_gzip');
  const outcomeVisible = $derived(draft.delivery.format !== 'csv_gzip');
  const stripeAdvanced = untrack(
    () =>
      draft.delivery.format === 'stripe' && Boolean(draft.delivery.stripeCustomerKey || draft.delivery.stripeValueKey)
  );

  function selectDelivery(type: ExportSink['type'], format?: ExportSink['format']) {
    draft.delivery = changeSinkDelivery(draft.delivery, type, format);
    if (type === 'stripe_meter' && !draft.destination.trim()) draft.destination = 'https://api.stripe.com';
  }

  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    const current = editingSink;
    if (!canMutate(current ? current.project_id : draft.project || null)) return;
    const checked = validateExportSink($state.snapshot(draft), current, !canManageInstallation);
    if (!action.check(checked)) return focusFormError(form);
    const accept = async () => {
      saved(Boolean(current));
      await client.invalidateQueries({ queryKey: observabilityKeys.root }, { throwOnError: true });
    };
    const feedback = {
      serverFields: { credential: 'credential' } as const,
      key: 'save',
      acceptPrefix: 'Saved, but the list could not be refreshed.',
      fallback: current ? 'The sink could not be updated.' : 'The sink could not be created.'
    };
    const accepted = current
      ? await action.run(() => updateExportSink(current, checked.value.update), accept, feedback)
      : await action.submit(checked.value.create, createExportSink, accept, feedback);
    if (!accepted) await focusFormError(form);
  }

  function handleClose() {
    if (!action.busy) action.reset();
    onClose();
  }
</script>

<Dialog
  title={editingSink ? SECTION_COPY.telemetryExports.editDialogTitle : SECTION_COPY.telemetryExports.createDialogTitle}
  placement="side"
  {dirty}
  busy={action.busy}
  dismissOnBackdrop={false}
  onClose={handleClose}
>
  {#snippet children(close)}
    <form novalidate onsubmit={submit}>
      <fieldset disabled={action.busy}>
        <div class="form-grid">
          <InputField label="Name" error={action.fieldErrors.name} required bind:value={draft.name} />
          <SelectField
            label="Type"
            value={draft.delivery.type}
            options={typeOptions}
            disabled={!!editingSink}
            onchange={(event) => {
              const type = event.currentTarget.value;
              if (isSinkType(type)) selectDelivery(type);
            }}
          />
          <InputField
            label="Destination"
            error={action.fieldErrors.destination}
            required
            placeholder="https://collector.example.com/olp or bucket URL"
            bind:value={draft.destination}
          />
          <ProjectScopeField
            id="sink-project"
            bind:value={draft.project}
            unassigned={canManageInstallation}
            disabled={!!editingSink}
          />
          <SelectField
            label="Format"
            value={draft.delivery.format}
            options={sinkTypeFormats[draft.delivery.type]}
            disabled={!!editingSink}
            onchange={(event) => {
              const option = sinkTypeFormats[draft.delivery.type].find(
                (choice) => choice.value === event.currentTarget.value
              );
              if (option) selectDelivery(draft.delivery.type, option.value);
            }}
          />
          <fieldset class="form-field">
            <legend>Streams</legend>
            {#each sinkStreamOptions as stream (stream.value)}
              {#if stream.value !== 'focus' || focusVisible}
                <CheckField
                  label={stream.label}
                  checked={draft.delivery.streams.some((value) => value === stream.value)}
                  disabled={!!editingSink || streamLock !== null}
                  aria-invalid={action.fieldErrors.streams ? 'true' : undefined}
                  aria-describedby={action.fieldErrors.streams ? streamsErrorId : undefined}
                  onchange={() => {
                    draft.delivery = toggleSinkStream(draft.delivery, stream.value);
                  }}
                />
              {/if}
            {/each}
            {#if streamLock}<small>This format carries {streamLock[0]} only.</small>{/if}
            {#if action.fieldErrors.streams}<p class="field-error" id={streamsErrorId}>
                {action.fieldErrors.streams}
              </p>{/if}
          </fieldset>
          <FormField label="Only for project">
            {#snippet control(attributes)}
              <EntityPicker
                {...attributes}
                source={projectOptions}
                bind:value={draft.filterProject}
                emptyLabel="All projects"
              />
            {/snippet}
          </FormField>
          <FormField label="Route filter">
            {#snippet control(attributes)}
              <EntityPicker
                {...attributes}
                source={routeSlugOptions}
                bind:value={draft.filterRoute}
                emptyLabel="All routes"
              />
            {/snippet}
          </FormField>
          {#if outcomeVisible}
            <SelectField
              label="Outcome filter"
              placeholder="All outcomes"
              options={outcomeOptions}
              bind:value={draft.filterOutcome}
            />
          {/if}
          {#if draft.delivery.type === 'stripe_meter'}
            <InputField
              label="Restricted API key"
              error={action.fieldErrors.credential}
              type="password"
              autocomplete="off"
              placeholder={editingSink ? 'Blank keeps the stored key' : 'rk_…'}
              bind:value={draft.stripeKey}
            />
          {:else}
            <KeyValueField
              full
              secret
              label="Credential fields"
              jsonLabel="Credential JSON"
              hint={editingSink
                ? `${SECRETS.credentialJsonReplacePlaceholder}. ${SECRETS.writeOnlyHint}`
                : SECRETS.writeOnlyHint}
              keyPlaceholder="token"
              valuePlaceholder="Enter secret value"
              template={'{\n  "token": ""\n}'}
              jsonPlaceholder={editingSink
                ? SECRETS.credentialJsonReplacePlaceholder
                : SECRETS.credentialJsonPlaceholder}
              error={action.fieldErrors.credential}
              bind:value={draft.credential}
            />
            {#if editingSink}
              <CheckField label="Clear stored credential" bind:checked={draft.clearCredential} />
            {/if}
          {/if}
          {#if draft.delivery.format === 'csv_gzip'}
            <SelectField
              label={FIELDS.focusCostBasis.label}
              options={costBasisOptions}
              disabled={!!editingSink}
              hint={editingSink ? FIELDS.focusCostBasis.lockedHint : FIELDS.focusCostBasis.hint}
              bind:value={draft.delivery.focusCostBasis}
            />
            <InputField
              label={FIELDS.focusStartDate.label}
              type="date"
              hint={FIELDS.focusStartDate.hint}
              bind:value={draft.delivery.focusStartDate}
            />
          {:else if draft.delivery.format === 'cloudevents'}
            <InputField
              label={FIELDS.cloudEventsSource.label}
              placeholder={FIELDS.cloudEventsSource.placeholder}
              hint={FIELDS.cloudEventsSource.hint}
              bind:value={draft.delivery.ceSource}
            />
          {:else if draft.delivery.format === 'stripe'}
            <StripeMeterFields bind:delivery={draft.delivery} {memberships} sinkStripeAdvanced={stripeAdvanced} />
          {/if}
        </div>
      </fieldset>
      <FormErrorSummary message={action.error} />
      <FormActions
        sticky
        submit={editingSink ? 'Save sink' : 'Create sink'}
        busyLabel="Saving…"
        busy={action.busy}
        disabled={!draft.name.trim() || !draft.destination.trim() || (!editingSink && !draft.delivery.streams.length)}
        onCancel={close}
      />
    </form>
  {/snippet}
</Dialog>
