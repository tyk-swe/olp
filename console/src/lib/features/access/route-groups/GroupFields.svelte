<script lang="ts">
  import TextareaField from '#lib/components/TextareaField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Button from '#lib/components/Button.svelte';
  import type { GroupForm } from './policy';
  let { form = $bindable(), disabled = false }: { form: GroupForm; disabled?: boolean } = $props();
</script>

<fieldset {disabled}>
  <legend>Route groups</legend>
  <p class="section-help">
    Keys can reference these named sets alongside explicit routes. Empty or removed groups grant no routes. Route slugs
    must belong to this project; future slugs may be declared before creation.
  </p>
  {#each form as row (row.id)}
    <div class="group-row">
      <InputField label="Group name" bind:value={row.name} maxlength={100} />
      <TextareaField
        label="Member routes"
        bind:value={row.routes}
        placeholder="chat, embeddings"
        rows={2}
        hint="Separate route slugs with commas or spaces."
      />
      <Button variant="quiet" small onclick={() => (form = form.filter((item) => item.id !== row.id))}>
        Remove group {row.name}
      </Button>
    </div>
  {/each}
  <Button
    small
    disabled={disabled || form.length >= 64}
    onclick={() => (form = [...form, { id: crypto.randomUUID(), name: '', routes: '' }])}
  >
    Add route group
  </Button>
</fieldset>

<style>
  legend {
    font-weight: 600;
  }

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
