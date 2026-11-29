<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import { timeInputType } from '#lib/listing/filters.js';
  import type { RequestListState } from '#lib/features/usage/history/requestListState.js';

  let {
    listState = $bindable(),
    onApply,
    onReset
  }: {
    listState: RequestListState;
    onApply: (event: SubmitEvent) => void;
    onReset: () => void;
  } = $props();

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

<form class="card filters" aria-label="Request filters" onsubmit={onApply}>
  <div class="form-grid">
    <label class="form-field">
      Route <input
        bind:value={listState.route}
        name="route"
        placeholder="support-chat"
      />
    </label>
    <label class="form-field">
      Model <input bind:value={listState.model} name="model" />
    </label>
    <label class="form-field">
      Status code <input
        bind:value={listState.statusCode}
        name="status"
        inputmode="numeric"
        pattern={'[0-9]{1,5}'}
        placeholder="429"
      />
    </label>
    <label class="form-field">
      From <input
        bind:value={listState.startedAfter}
        name="after"
        type={timeInputType(listState.startedAfter)}
      />
    </label>
    <label class="form-field">
      To <input
        bind:value={listState.startedBefore}
        name="before"
        type={timeInputType(listState.startedBefore)}
      />
    </label>
  </div>
  <Advanced label="More filters" open={hasMoreFilters}>
    <div class="form-grid">
      <label class="form-field">
        Operation <input
          bind:value={listState.operation}
          name="operation"
          placeholder="generation"
        />
      </label>
      <label class="form-field">
        Error class <input bind:value={listState.errorClass} name="error" />
      </label>
      <label class="form-field">
        Provider ID <input
          bind:value={listState.providerId}
          name="provider"
          class="mono"
        />
      </label>
      <label class="form-field">
        API key ID <input
          bind:value={listState.apiKeyId}
          name="key"
          class="mono"
        />
      </label>
      <label class="form-field">
        Project ID <input
          bind:value={listState.projectId}
          name="project"
          class="mono"
        />
      </label>
      <label class="form-field">
        Session ID <input
          bind:value={listState.sessionId}
          name="session"
          class="mono"
        />
      </label>
      <label class="form-field">
        Attribution key <input
          bind:value={listState.attributionKey}
          name="attribution_key"
        />
      </label>
      <label class="form-field">
        Attribution value <input
          bind:value={listState.attributionValue}
          name="attribution_value"
        />
      </label>
    </div>
  </Advanced>
  <div class="form-actions">
    <button class="button button-primary" type="submit">Apply</button>
    <button class="button button-secondary" type="button" onclick={onReset}>
      Reset
    </button>
  </div>
</form>

<style>
  .filters {
    display: grid;
    gap: var(--space);
    margin-top: 1.5rem;
    padding: var(--pad-card);
  }
  .filters .form-grid {
    grid-template-columns: repeat(auto-fill, minmax(min(100%, 13rem), 1fr));
  }
</style>
