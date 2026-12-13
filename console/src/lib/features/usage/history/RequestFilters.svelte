<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { timeInputType } from '#lib/listing/filters.js';
  import type { RequestListState } from '#lib/features/usage/history/requestListState.js';

  let {
    listState = $bindable(),
    onApply,
    onReset
  }: { listState: RequestListState; onApply: (event: SubmitEvent) => void; onReset: () => void } = $props();

  const hasMoreFilters = $derived(
    Boolean(
      listState.operation ||
      listState.errorClass ||
      listState.providerId ||
      listState.apiKeyId ||
      listState.projectId ||
      listState.sessionId ||
      listState.attributionKey ||
      listState.attributionValue
    )
  );
</script>

<form class="card report-filters" aria-label="Request filters" onsubmit={onApply}>
  <div class="form-grid request-fields">
    <InputField label="Route" name="route" placeholder="support-chat" bind:value={listState.route} />
    <InputField label="Model" name="model" bind:value={listState.model} />
    <InputField
      label="Status code"
      name="status"
      inputmode="numeric"
      pattern={'[0-9]{1,5}'}
      placeholder="429"
      bind:value={listState.statusCode}
    />
    <InputField
      label="From"
      name="after"
      type={timeInputType(listState.startedAfter)}
      bind:value={listState.startedAfter}
    />
    <InputField
      label="To"
      name="before"
      type={timeInputType(listState.startedBefore)}
      bind:value={listState.startedBefore}
    />
  </div>
  <Advanced label="More filters" open={hasMoreFilters}>
    <div class="form-grid">
      <InputField label="Operation" name="operation" placeholder="generation" bind:value={listState.operation} />
      <InputField label="Error class" name="error" bind:value={listState.errorClass} />
      <InputField label="Provider ID" name="provider" class="mono" bind:value={listState.providerId} />
      <InputField label="API key ID" name="key" class="mono" bind:value={listState.apiKeyId} />
      <InputField label="Project ID" name="project" class="mono" bind:value={listState.projectId} />
      <InputField label="Session ID" name="session" class="mono" bind:value={listState.sessionId} />
      <InputField label="Attribution key" name="attribution_key" bind:value={listState.attributionKey} />
      <InputField label="Attribution value" name="attribution_value" bind:value={listState.attributionValue} />
    </div>
  </Advanced>
  <FormActions submit="Apply" onCancel={onReset} cancelLabel="Reset" />
</form>

<style>
  @container (min-width: 52rem) {
    .report-filters .request-fields {
      grid-template-columns: repeat(2, minmax(0, 1fr)) 7rem repeat(2, minmax(13rem, 1.25fr));
    }
  }
</style>
