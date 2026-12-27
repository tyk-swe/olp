<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import { routeSlugOptions, upstreamModelOptions } from '#lib/domain/options.js';
  import LimitFields from './LimitFields.svelte';
  import {
    namedLimitEditors,
    namedLimitRow,
    type NamedLimitKind,
    type NamedLimitRow,
    type NamedLimitRowError
  } from './namedLimits';
  let {
    form = $bindable(),
    kind = 'template',
    disabled = false,
    rowErrors = {},
    onchange
  }: {
    form: NamedLimitRow[];
    kind?: NamedLimitKind;
    disabled?: boolean;
    rowErrors?: Record<string, NamedLimitRowError>;
    onchange?: () => void;
  } = $props();
  const editor = $derived(namedLimitEditors[kind]);
  let fieldsetEl = $state<HTMLFieldSetElement>();

  function removeRow(id: string, index: number, origin?: Element | null) {
    form = form.filter((entry) => entry.id !== id);
    onchange?.();
    void focusAfterRemoval({
      index,
      origin,
      container: () => fieldsetEl,
      getItems: () => fieldsetEl?.querySelectorAll<HTMLButtonElement>('[data-remove-limit]'),
      fallback: '[data-add-limit]'
    });
  }
</script>

<fieldset bind:this={fieldsetEl} {disabled}>
  <legend>{editor.legend}</legend>
  {#each form as row, index (row.id)}
    {@const rowError = rowErrors[row.id]}
    <div class="limit-row" data-limit-row={index}>
      {#if kind === 'route'}
        <FormField label={editor.label} error={rowError?.name}>
          {#snippet control(attributes)}
            <EntityPicker
              {...attributes}
              source={routeSlugOptions}
              emptyLabel="Search routes…"
              allowCustom
              maxlength={100}
              manualLabel="Enter route slug"
              manualPlaceholder="openai/*"
              {disabled}
              bind:value={row.name}
              onchange={() => onchange?.()}
            />
          {/snippet}
        </FormField>
      {:else if kind === 'model'}
        <FormField label={editor.label} error={rowError?.name}>
          {#snippet control(attributes)}
            <EntityPicker
              {...attributes}
              source={upstreamModelOptions}
              emptyLabel="Search upstream models…"
              allowCustom
              maxlength={256}
              manualLabel="Enter custom model ID"
              manualPlaceholder="anthropic/claude-sonnet-4-20250514"
              {disabled}
              bind:value={row.name}
              onchange={() => onchange?.()}
            />
          {/snippet}
        </FormField>
      {:else}
        <InputField
          label={editor.label}
          maxlength={100}
          error={rowError?.name}
          bind:value={row.name}
          oninput={() => onchange?.()}
          onchange={() => onchange?.()}
        />
      {/if}
      <LimitFields
        keyScoped={kind === 'route' || kind === 'model'}
        prefix={`route-limit-${row.id}`}
        errors={rowError?.limits}
        bind:form={row.limits}
        onchange={() => onchange?.()}
      />
      <Button
        variant="quiet"
        small
        data-remove-limit
        srContext={row.name.trim() || `${index + 1}`}
        onclick={(event) => removeRow(row.id, index, event.currentTarget)}
      >
        Remove {editor.item}
      </Button>
    </div>
  {/each}
  <Button
    data-add-limit
    disabled={disabled || form.length >= editor.maxEntries}
    onclick={() => {
      form = [...form, namedLimitRow()];
      onchange?.();
    }}
  >
    Add {editor.item}
  </Button>
</fieldset>

<style>
  fieldset {
    min-width: 0;
    margin: 1rem 0;
  }
  .limit-row {
    display: grid;
    gap: 1rem;
    border-top: 1px solid var(--border-hairline);
    padding-top: 1rem;
    margin: 1rem 0;
  }
  .limit-row :global(.button) {
    justify-self: start;
  }
</style>
