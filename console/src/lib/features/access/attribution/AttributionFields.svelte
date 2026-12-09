<script lang="ts">
  import InputField from '#lib/components/InputField.svelte';
  import Button from '#lib/components/Button.svelte';
  import type { AttributionForm } from './policy';
  let { form = $bindable(), disabled = false }: { form: AttributionForm; disabled?: boolean } = $props();
</script>

<fieldset {disabled}>
  <legend>Attribution policy</legend>
  <p class="section-help">
    Required labels must be supplied by the caller or a pinned default. Project requirements also apply. Callers cannot
    change pinned values.
  </p>
  <InputField
    label="Required attribution keys"
    bind:value={form.required}
    placeholder="team, environment"
    hint="Separate keys with commas. Caller-supplied keys must also be in the key's allowed attribution keys."
  />
  {#each form.defaults as row (row.id)}
    <div class="pin">
      <InputField label="Pinned label" bind:value={row.key} maxlength={32} />
      <InputField label="Pinned value" bind:value={row.value} maxlength={64} />
      <Button
        variant="quiet"
        small
        onclick={() => (form.defaults = form.defaults.filter((entry) => entry.id !== row.id))}
      >
        Remove pinned label
      </Button>
    </div>
  {/each}
  <Button
    small
    disabled={form.defaults.length >= 4}
    onclick={() => form.defaults.push({ id: crypto.randomUUID(), key: '', value: '' })}
  >
    Add pinned label
  </Button>
</fieldset>

<style>
  fieldset {
    margin: 1rem 0;
  }
  legend {
    font-weight: 600;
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
