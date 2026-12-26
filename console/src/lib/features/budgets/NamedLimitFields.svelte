<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import LimitFields from './LimitFields.svelte';
  import { namedLimitEditors, namedLimitRow, type NamedLimitKind, type NamedLimitRow } from './namedLimits';
  let {
    form = $bindable(),
    kind = 'template',
    disabled = false
  }: { form: NamedLimitRow[]; kind?: NamedLimitKind; disabled?: boolean } = $props();
  const editor = $derived(namedLimitEditors[kind]);
  let fieldsetEl = $state<HTMLFieldSetElement>();

  function removeRow(id: string, index: number, origin?: Element | null) {
    form = form.filter((entry) => entry.id !== id);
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
    <div class="limit-row">
      <InputField label={editor.label} maxlength={100} bind:value={row.name} />
      <LimitFields
        keyScoped={kind === 'route' || kind === 'model'}
        prefix={`route-limit-${row.id}`}
        bind:form={row.limits}
      />
      <Button
        variant="quiet"
        small
        data-remove-limit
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
    }}
  >
    Add {editor.item}
  </Button>
</fieldset>

<style>
  fieldset {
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
