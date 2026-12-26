<script lang="ts">
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Button from '#lib/components/Button.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import { routeSlugOptions } from '#lib/domain/options.js';
  import type { GroupForm } from './policy';
  let { form = $bindable(), disabled = false }: { form: GroupForm; disabled?: boolean } = $props();
  let fieldsetEl = $state<HTMLFieldSetElement>();

  function removeGroup(id: string, index: number, origin?: Element | null) {
    form = form.filter((item) => item.id !== id);
    void focusAfterRemoval({
      index,
      origin,
      container: () => fieldsetEl,
      getItems: () => fieldsetEl?.querySelectorAll<HTMLButtonElement>('[data-remove-group]'),
      fallback: '[data-add-group]'
    });
  }
</script>

<fieldset bind:this={fieldsetEl} {disabled}>
  <legend>Route groups</legend>
  {#each form as row, index (row.id)}
    <div class="group-row">
      <InputField label="Group name" bind:value={row.name} maxlength={100} />
      <FormField label="Member routes">
        {#snippet control(attributes)}
          <EntityPicker
            {...attributes}
            multiple
            source={routeSlugOptions}
            emptyLabel="Choose member routes"
            {disabled}
            bind:value={row.routes}
          />
        {/snippet}
      </FormField>
      <Button
        variant="quiet"
        small
        data-remove-group
        onclick={(event) => removeGroup(row.id, index, event.currentTarget)}
      >
        Remove group {row.name}
      </Button>
    </div>
  {/each}
  <Button
    small
    data-add-group
    disabled={disabled || form.length >= 64}
    onclick={() => (form = [...form, { id: crypto.randomUUID(), name: '', routes: '' }])}
  >
    Add route group
  </Button>
</fieldset>

<style>
  .group-row {
    display: grid;
    gap: 0.75rem;
    padding-block: var(--space);
    border-top: 1px solid var(--border-hairline);
  }

  .group-row :global(button) {
    justify-self: start;
  }
</style>
