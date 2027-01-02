<script lang="ts">
  import FormDialog from '#lib/components/FormDialog.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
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
  import { createExportSink, testExportSink, updateExportSink, type ExportSink } from './api';
  import { exportSinkDraft, validateExportSink, type ExportSinkField } from './exportSinkDraft';
  import { observabilityKeys } from './api';
  import {
    compatiblePresets,
    emptyPresetFields,
    findPreset,
    isPresetId,
    regionEndpointForSink,
    type ExportSinkPresetId
  } from './presets';
  import {
    isSinkType,
    sinkOutcomeLabels,
    sinkStreamOptions,
    sinkTypeFormats,
    sinkTypeLabels,
    type SinkOutcome
  } from './presentation';
  import { changeSinkDelivery, isTraceStream, toggleSinkStream } from './sinkSettings';
  import SinkTestAction from './SinkTestAction.svelte';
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
  const presetChoices = $derived(compatiblePresets(editingSink));
  const presetOptions = $derived(presetChoices.map((preset) => ({ value: preset.id, label: preset.label })));
  const activePreset = $derived(findPreset(draft.preset));
  const regionOptions = $derived(
    (activePreset.regions ?? []).map((region) => ({ value: region.id, label: region.label }))
  );
  const usingPreset = $derived(draft.preset !== 'custom' && draft.delivery.type !== 'stripe_meter');
  const keepsStoredCredential = $derived(editingSink !== null && draft.destination.trim() === editingSink.destination);
  const presetLockHint = $derived(
    !editingSink && usingPreset
      ? `Locked by the ${activePreset.label} preset. Switch Vendor preset to Custom to unlock.`
      : editingSink && usingPreset
        ? `Locked for existing sinks (${activePreset.label} preset).`
        : undefined
  );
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

  function selectPreset(presetId: ExportSinkPresetId) {
    const preset = findPreset(presetId);
    draft.preset = preset.id;
    draft.presetFields = emptyPresetFields(preset);
    draft.credential = '';
    if (!editingSink && preset.type && preset.format) {
      const next = changeSinkDelivery(draft.delivery, preset.type, preset.format);
      if (preset.defaultStreams) {
        if (next.type === 'otlp_traces') {
          draft.delivery = { ...next, streams: preset.defaultStreams.filter(isTraceStream) };
        } else if (next.format !== 'cloudevents' && next.format !== 'stripe' && next.format !== 'csv_gzip') {
          draft.delivery = { ...next, streams: [...preset.defaultStreams] };
        } else {
          draft.delivery = next;
        }
      } else {
        draft.delivery = next;
      }
    }
    const firstRegion = preset.regions?.[0];
    draft.presetRegion = firstRegion?.id ?? '';
    if (!editingSink && firstRegion) {
      draft.destination = regionEndpointForSink(firstRegion.endpoint, draft.delivery.type);
    }
  }

  function selectRegion(regionId: string) {
    draft.presetRegion = regionId;
    const regions = activePreset.regions ?? [];
    const region = regions.find((item) => item.id === regionId);
    if (!region) return;
    const currentDestination = draft.destination.trim().toLowerCase();
    const matchesKnownRegion = regions.some(
      (item) => regionEndpointForSink(item.endpoint, draft.delivery.type).toLowerCase() === currentDestination
    );
    if (!editingSink || matchesKnownRegion) {
      draft.destination = regionEndpointForSink(region.endpoint, draft.delivery.type);
    }
  }

  function selectDelivery(type: ExportSink['type'], format?: ExportSink['format']) {
    draft.preset = 'custom';
    draft.presetRegion = '';
    draft.presetFields = {};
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
      serverFields: { credential: 'credential', credential_patch: 'credential' } as const,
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

<FormDialog
  title={editingSink ? SECTION_COPY.telemetryExports.editDialogTitle : SECTION_COPY.telemetryExports.createDialogTitle}
  placement="side"
  requiredLegend
  {dirty}
  busy={action.busy}
  onClose={handleClose}
>
  {#snippet children(close)}
    <form novalidate onsubmit={submit}>
      <fieldset disabled={action.busy}>
        <div class="form-grid">
          <InputField label="Name" error={action.fieldErrors.name} required bind:value={draft.name} />
          {#if presetOptions.length > 1}
            <SelectField
              label="Vendor preset"
              value={draft.preset}
              options={presetOptions}
              hint={activePreset.description}
              onchange={(event) => {
                const value = event.currentTarget.value;
                if (isPresetId(value)) selectPreset(value);
              }}
            />
          {/if}
          {#if regionOptions.length > 0}
            <SelectField
              label="Region"
              value={draft.presetRegion}
              options={regionOptions}
              onchange={(event) => selectRegion(event.currentTarget.value)}
            />
          {/if}
          <SelectField
            label="Type"
            value={draft.delivery.type}
            options={typeOptions}
            hint={presetLockHint}
            disabled={!!editingSink || usingPreset}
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
            hint={presetLockHint}
            disabled={!!editingSink || usingPreset}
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
              {#if (stream.value !== 'focus' || focusVisible) && (draft.delivery.type !== 'otlp_traces' || isTraceStream(stream.value))}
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
            {#if draft.delivery.type === 'otlp_traces'}
              <small>OTLP traces sinks carry trace-compatible streams only.</small>
            {/if}
            <FieldError id={streamsErrorId} message={action.fieldErrors.streams} />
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
          {:else if usingPreset}
            {#each activePreset.fields as field, index (field.key)}
              <InputField
                label={field.label}
                type={field.secret ? 'password' : 'text'}
                autocomplete="off"
                placeholder={keepsStoredCredential ? 'Blank keeps the stored credential' : field.placeholder}
                hint={field.hint ?? (index === 0 ? SECRETS.writeOnlyHint : undefined)}
                error={index === 0 ? action.fieldErrors.credential : undefined}
                disabled={draft.clearCredential}
                bind:value={draft.presetFields[field.key]}
              />
            {/each}
            {#if editingSink}
              <div class="clear-credential-field">
                <CheckField label="Clear stored credential" bind:checked={draft.clearCredential} />
                {#if draft.clearCredential}
                  <small class="clear-credential-hint">
                    Stored credentials will be removed when you save this sink.
                  </small>
                {/if}
              </div>
            {/if}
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
              disabled={draft.clearCredential}
              error={action.fieldErrors.credential}
              bind:value={draft.credential}
            />
            {#if editingSink}
              <div class="clear-credential-field">
                <CheckField label="Clear stored credential" bind:checked={draft.clearCredential} />
                {#if draft.clearCredential}
                  <small class="clear-credential-hint">
                    Stored credentials will be removed when you save this sink.
                  </small>
                {/if}
              </div>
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
      >
        {#if editingSink && canMutate(editingSink.project_id)}
          <SinkTestAction
            presentation="inline"
            label="Test saved sink"
            variant="secondary"
            small={false}
            sinkName={editingSink.name}
            disabled={action.busy}
            note={dirty ? 'Tests the last saved sink configuration, not unsaved edits.' : ''}
            runTest={(signal) => testExportSink(editingSink.export_sink_id, signal)}
          />
        {/if}
      </FormActions>
    </form>
  {/snippet}
</FormDialog>

<style>
  .clear-credential-field {
    display: grid;
    gap: 0.25rem;
    grid-column: 1 / -1;
  }

  .clear-credential-hint {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
</style>
