<script lang="ts">
  import { resolve } from '$app/paths';
  import Advanced from '#lib/components/Advanced.svelte';
  import DateTimeField from '#lib/components/DateTimeField.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { ERROR_CLASS_LABELS } from '#lib/copy/glossary.js';
  import {
    apiKeyOptions,
    guardrailOptions,
    projectOptions,
    providerOptions,
    routeSlugOptions
  } from '#lib/domain/options.js';
  import { stateTitle } from '#lib/format.js';
  import { timeInputType, UUID } from '#lib/listing/filters.js';
  import { OPERATION_KINDS } from '#lib/management/enums.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    requestSearch,
    TRACE_ID,
    traceWaterfallSearch,
    type RequestListState
  } from '#lib/features/usage/history/requestListState.js';
  import AttributionFilterBuilder from '../AttributionFilterBuilder.svelte';

  const STATUS_PRESETS = [
    { value: '', label: 'All' },
    { value: 'errors', label: 'Errors' },
    { value: '4xx', label: '4xx' },
    { value: '5xx', label: '5xx' },
    { value: '2xx', label: '2xx' }
  ] as const;

  const OPERATION_OPTIONS = OPERATION_KINDS.map((kind) => ({ value: kind, label: stateTitle(kind) }));

  const CACHE_RESULT_OPTIONS = [
    { value: 'any_hit', label: 'Any hit' },
    { value: 'hit', label: 'Exact hit' },
    { value: 'semantic-hit', label: 'Semantic hit' },
    { value: 'miss', label: 'Miss' },
    { value: 'bypass', label: 'Bypass' }
  ] as const;

  const FEEDBACK_OPTIONS = [
    { value: 'true', label: 'With feedback' },
    { value: 'false', label: 'Without feedback' }
  ] as const;

  const PAYLOAD_OPTIONS = [
    { value: 'true', label: 'Captured payload available' },
    { value: 'false', label: 'No captured payload' }
  ] as const;

  const ERROR_CLASS_OPTIONS = Object.entries(ERROR_CLASS_LABELS).map(([value, label]) => ({ value, label }));

  const GUARDRAIL_OUTCOME_OPTIONS = [
    { value: 'monitored', label: 'Monitored' },
    { value: 'blocked', label: 'Blocked' },
    { value: 'redacted', label: 'Redacted' },
    { value: 'masked', label: 'Masked' },
    { value: 'annotated', label: 'Annotated' },
    { value: 'failed_open', label: 'Failed open' },
    { value: 'failed_closed', label: 'Failed closed' },
    { value: 'passed', label: 'Passed' },
    { value: 'skipped', label: 'Skipped' }
  ] as const;

  let {
    listState = $bindable(),
    onApply,
    onReset,
    onStatusClassChange
  }: {
    listState: RequestListState;
    onApply: (event: SubmitEvent) => void;
    onReset: () => void;
    onStatusClassChange: () => void;
  } = $props();

  const role = useRole();
  const idLookupValue = $derived(listState.requestId || listState.traceId);
  const validTraceId = $derived(TRACE_ID.test(listState.traceId.trim()) ? listState.traceId.trim().toLowerCase() : '');
  const openTraceHref = $derived.by(() => {
    if (!validTraceId) return '';
    const search = traceWaterfallSearch({
      projectId: listState.projectId.trim() || listState.applied.project_id,
      returnSearch: requestSearch(listState.applied)
    });
    return resolve(`traces/${encodeURIComponent(validTraceId)}${search ? `?${search}` : ''}`);
  });
  const statusPresetValue = $derived(listState.statusCode.trim() ? '__exact__' : listState.statusClass);

  const hasMoreFilters = $derived(
    Boolean(
      listState.errorClass ||
      listState.providerId ||
      listState.apiKeyId ||
      listState.projectId ||
      listState.attributionKey ||
      listState.attributionValue ||
      listState.hasFeedback ||
      listState.feedbackMin ||
      listState.feedbackMax ||
      listState.hasPayload ||
      listState.guardrailId ||
      listState.guardrailOutcome ||
      listState.attributions.some((row) => row.key.trim() || row.value.trim())
    )
  );

  function handleStatusPresetChange(value: string) {
    listState.statusClass = value;
    listState.statusCode = '';
    onStatusClassChange();
  }

  function handleStatusCodeInput() {
    if (listState.statusCode.trim()) {
      listState.statusClass = '';
    }
  }

  function handleIdLookupInput(event: Event) {
    const raw = (event.currentTarget as HTMLInputElement).value;
    const trimmed = raw.trim();
    if (!trimmed) {
      listState.requestId = '';
      listState.traceId = '';
      return;
    }
    if (UUID.test(trimmed)) {
      listState.requestId = trimmed;
      listState.traceId = '';
    } else {
      listState.requestId = '';
      listState.traceId = raw;
    }
  }
</script>

<form novalidate class="card report-filters" aria-label="Request filters" onsubmit={onApply}>
  <div class="status-strip">
    <div class="status-presets">
      <SegmentedRadioGroup
        label="Status"
        name="status_class"
        value={statusPresetValue}
        items={STATUS_PRESETS}
        onChange={handleStatusPresetChange}
      />
    </div>
    <div class="status-strip-inputs">
      <div class="status-code-field">
        <InputField
          label="Status code"
          name="status"
          class="mono"
          inputmode="numeric"
          placeholder="429"
          bind:value={listState.statusCode}
          oninput={handleStatusCodeInput}
        />
      </div>
      <div class="id-lookup-field">
        <InputField
          label="Request / Trace ID"
          name="id_lookup"
          class="mono"
          placeholder="Paste request UUID or trace ID"
          value={idLookupValue}
          oninput={handleIdLookupInput}
        />
      </div>
      <div class="session-id-field">
        <InputField
          label="Session ID"
          name="session"
          class="mono"
          placeholder="Any session"
          bind:value={listState.sessionId}
        />
      </div>
    </div>
  </div>

  <div class="form-grid request-fields">
    <FormField label="Route">
      {#snippet control(attributes)}
        <EntityPicker
          {...attributes}
          name="route"
          source={routeSlugOptions}
          emptyLabel="All routes"
          placeholder="support-chat"
          bind:value={listState.route}
        />
      {/snippet}
    </FormField>
    <InputField label="Model" name="model" placeholder="Any model" bind:value={listState.model} />
    <SelectField
      label="Operation"
      name="operation"
      placeholder="Any operation"
      options={OPERATION_OPTIONS}
      bind:value={listState.operation}
    />
    <SelectField
      label="Cache status"
      name="cache_result"
      placeholder="Any cache status"
      options={CACHE_RESULT_OPTIONS}
      bind:value={listState.cacheResult}
    />
    <DateTimeField
      label="From"
      name="after"
      type={timeInputType(listState.startedAfter)}
      bind:value={listState.startedAfter}
    />
    <DateTimeField
      label="To"
      name="before"
      type={timeInputType(listState.startedBefore)}
      bind:value={listState.startedBefore}
    />
    {#if role.allows('GET /api/v1/requests/{request_id}/payload')}
      <InputField
        label="Payload search"
        name="search"
        placeholder="Search captured prompts & responses"
        maxlength={200}
        bind:value={listState.search}
      />
    {/if}
  </div>

  <Advanced label="More filters" open={hasMoreFilters}>
    <div class="form-grid">
      <InputField
        label="Error class"
        name="error"
        class="mono"
        placeholder="Any error class"
        hint="Choose a common failure category or enter an exact error code."
        list="request-error-classes"
        autocomplete="off"
        bind:value={listState.errorClass}
      />
      <datalist id="request-error-classes">
        {#each ERROR_CLASS_OPTIONS as option (option.value)}
          <option value={option.value}>{option.label}</option>
        {/each}
      </datalist>
      <FormField label="Provider">
        {#snippet control(attributes)}
          <EntityPicker
            {...attributes}
            name="provider"
            source={providerOptions}
            emptyLabel="All providers"
            bind:value={listState.providerId}
          />
        {/snippet}
      </FormField>
      <FormField label="API key">
        {#snippet control(attributes)}
          <EntityPicker
            {...attributes}
            name="key"
            source={apiKeyOptions}
            emptyLabel="All API keys"
            bind:value={listState.apiKeyId}
          />
        {/snippet}
      </FormField>
      <FormField label="Project">
        {#snippet control(attributes)}
          <EntityPicker
            {...attributes}
            name="project"
            source={projectOptions}
            emptyLabel="All projects"
            bind:value={listState.projectId}
          />
        {/snippet}
      </FormField>
      <AttributionFilterBuilder
        bind:rows={listState.attributions}
        bind:match={listState.attributionMatch}
        namePrefix="request_attribution"
      />
      <SelectField
        label="Feedback"
        name="has_feedback"
        placeholder="Any feedback"
        options={FEEDBACK_OPTIONS}
        bind:value={listState.hasFeedback}
      />
      <InputField
        label="Min feedback score"
        name="feedback_min"
        class="mono"
        inputmode="decimal"
        placeholder="-10 to 10"
        bind:value={listState.feedbackMin}
      />
      <InputField
        label="Max feedback score"
        name="feedback_max"
        class="mono"
        inputmode="decimal"
        placeholder="-10 to 10"
        bind:value={listState.feedbackMax}
      />
      <SelectField
        label="Captured payload"
        name="has_payload"
        placeholder="Any capture state"
        options={PAYLOAD_OPTIONS}
        bind:value={listState.hasPayload}
      />
      <FormField label="Guardrail check">
        {#snippet control(attributes)}
          <EntityPicker
            {...attributes}
            name="guardrail_id"
            source={guardrailOptions}
            emptyLabel="All guardrail checks"
            placeholder="Any guardrail check"
            bind:value={listState.guardrailId}
          />
        {/snippet}
      </FormField>
      <SelectField
        label="Guardrail outcome"
        name="guardrail_outcome"
        placeholder="Any outcome"
        options={GUARDRAIL_OUTCOME_OPTIONS}
        bind:value={listState.guardrailOutcome}
      />
    </div>
  </Advanced>
  <FormActions submit="Apply" onCancel={onReset} cancelLabel="Reset">
    {#if validTraceId}
      <a class="button button-secondary" href={openTraceHref}> Open trace </a>
    {/if}
  </FormActions>
</form>

<style>
  .status-strip {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-end;
    justify-content: space-between;
    gap: 0.75rem 1rem;
    padding-bottom: 0.875rem;
    border-bottom: 1px solid var(--border);
  }
  .status-strip-inputs {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 13rem), 1fr));
    gap: 0.75rem;
    width: 100%;
  }
  .status-code-field,
  .id-lookup-field,
  .session-id-field {
    min-width: 0;
    width: auto;
    max-width: none;
  }
  @container (min-width: 52rem) {
    .status-strip-inputs {
      display: flex;
      flex-wrap: wrap;
      align-items: flex-end;
      justify-content: flex-end;
      flex: 1 1 28rem;
      width: auto;
    }
    .status-code-field {
      width: 6.5rem;
      flex: 0 0 auto;
    }
    .id-lookup-field {
      flex: 1 1 13rem;
      max-width: 18rem;
    }
    .session-id-field {
      flex: 1 1 11rem;
      max-width: 16rem;
    }
    .report-filters .request-fields {
      grid-template-columns: repeat(3, minmax(0, 1fr));
    }
  }
</style>
