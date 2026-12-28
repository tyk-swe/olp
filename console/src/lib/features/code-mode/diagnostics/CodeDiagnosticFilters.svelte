<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { FIELDS } from '#lib/copy/glossary.js';
  import type { ApiKey } from '#lib/domain/api-keys/api.js';
  import type { CodeAccount, CodeRoute } from '#lib/features/code-mode/api.js';
  import { diagnosticSections, type CodeDiagnosticsKind } from '#lib/features/code-mode/sections.js';

  let {
    filterForm = $bindable(),
    section,
    kind,
    routes = [],
    accounts = [],
    keys = [],
    onApply,
    onClear
  }: {
    filterForm: { attempt: string; route: string; key: string; account: string; binding: string; endUser: string };
    section: (typeof diagnosticSections)[CodeDiagnosticsKind];
    kind: CodeDiagnosticsKind;
    routes?: readonly CodeRoute[];
    accounts?: readonly CodeAccount[];
    keys?: readonly ApiKey[];
    onApply: (event: SubmitEvent) => void;
    onClear: () => void;
  } = $props();

  const hasIdFilters = $derived(kind === 'attempts' || section.filters.binding || section.filters.endUser);
  const hasActiveIdFilter = $derived(
    (kind === 'attempts' && !!filterForm.attempt) ||
      (section.filters.binding && !!filterForm.binding) ||
      (section.filters.endUser && !!filterForm.endUser)
  );
</script>

{#if section.filters.route || section.filters.key}
  <form
    novalidate
    class="filters"
    onsubmit={(event) => {
      filterForm.attempt = filterForm.attempt.trim().toLowerCase();
      filterForm.binding = filterForm.binding.trim().toLowerCase();
      filterForm.endUser = filterForm.endUser.trim().toLowerCase();
      onApply(event);
    }}
  >
    <div class="filter-bar">
      {#if section.filters.route}
        <SelectField
          label="Route"
          bind:value={filterForm.route}
          placeholder="All routes"
          options={routes.map((route) => ({ value: route.id, label: `/code/${route.slug}` }))}
        />
      {/if}
      {#if section.filters.key}
        <SelectField
          label="API key"
          bind:value={filterForm.key}
          placeholder="All keys"
          options={keys.map((key) => ({ value: key.id, label: key.name }))}
        />
      {/if}
      {#if section.filters.account}
        <SelectField
          label="Account"
          bind:value={filterForm.account}
          placeholder="All accounts"
          options={accounts.map((account) => ({ value: account.id, label: account.name }))}
        />
      {/if}
      <Button small type="submit">Apply</Button>
      <Button variant="quiet" small onclick={onClear}>Clear</Button>
    </div>

    {#if hasIdFilters}
      <Advanced label="Filter by ID" open={hasActiveIdFilter}>
        <div class="id-grid">
          {#if kind === 'attempts'}
            <InputField
              label={FIELDS.codeAttemptId.label}
              bind:value={filterForm.attempt}
              placeholder={FIELDS.codeAttemptId.placeholder}
              hint={FIELDS.codeAttemptId.hint}
            />
          {/if}
          {#if section.filters.binding}
            <InputField
              label={FIELDS.codeBindingId.label}
              bind:value={filterForm.binding}
              placeholder={FIELDS.codeBindingId.placeholder}
              hint={FIELDS.codeBindingId.hint}
            />
          {/if}
          {#if section.filters.endUser}
            <InputField
              label={FIELDS.endUserHash.label}
              bind:value={filterForm.endUser}
              placeholder="SHA-256 hash or unidentified"
              hint={FIELDS.endUserHash.hint}
            />
          {/if}
        </div>
      </Advanced>
    {/if}
  </form>
{/if}

<style>
  .filters {
    display: grid;
    gap: 0.75rem;
  }

  .filter-bar {
    margin-top: 0;
  }

  .filter-bar :global(.form-field) {
    flex: 1 1 11rem;
  }

  .id-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(14rem, 1fr));
    gap: 0.75rem;
  }
</style>
