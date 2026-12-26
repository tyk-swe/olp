<script lang="ts">
  import InputField from '#lib/components/InputField.svelte';
  import Button from '#lib/components/Button.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import { MAX_ATTRIBUTION_KEYS, type AttributionForm } from './policy';
  let { form = $bindable(), disabled = false }: { form: AttributionForm; disabled?: boolean } = $props();
  let fieldsetEl = $state<HTMLFieldSetElement>();

  function removeDefault(id: string, index: number, origin?: Element | null) {
    form.defaults = form.defaults.filter((entry) => entry.id !== id);
    void focusAfterRemoval({
      index,
      origin,
      container: () => fieldsetEl,
      getItems: () => fieldsetEl?.querySelectorAll<HTMLButtonElement>('[data-remove-pin]'),
      fallback: '[data-add-pin]'
    });
  }
</script>

<fieldset bind:this={fieldsetEl} {disabled}>
  <legend>Attribution policy</legend>
  <InputField
    label="Required attribution keys"
    bind:value={form.required}
    placeholder="team, environment"
    hint="Comma-separated; must also be in key's allowed keys."
  />
  {#each form.defaults as row, index (row.id)}
    <div class="pin">
      <InputField label="Pinned label" bind:value={row.key} />
      <InputField label="Pinned value" bind:value={row.value} />
      <Button
        variant="quiet"
        small
        data-remove-pin
        srContext={row.key || `row ${index + 1}`}
        onclick={(event) => removeDefault(row.id, index, event.currentTarget)}
      >
        Remove pinned label
      </Button>
    </div>
  {/each}
  <Button
    small
    data-add-pin
    disabled={form.defaults.length >= MAX_ATTRIBUTION_KEYS}
    onclick={() => form.defaults.push({ id: crypto.randomUUID(), key: '', value: '' })}
  >
    Add pinned label
  </Button>
</fieldset>

<style>
  fieldset {
    margin: 1rem 0;
  }
  .pin {
    display: flex;
    flex-wrap: wrap;
    align-items: end;
    gap: 0.75rem;
    margin: 1rem 0;
  }
  .pin :global(.form-field) {
    flex: 1 1 10rem;
  }
</style>
