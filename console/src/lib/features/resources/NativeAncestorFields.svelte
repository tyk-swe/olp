<script lang="ts">
  import InputField from '#lib/components/InputField.svelte';

  let {
    ancestors,
    parents = $bindable(),
    disabled = false
  }: { ancestors: readonly string[]; parents: string[]; disabled?: boolean } = $props();
</script>

{#each ancestors as kind, index (index)}
  <InputField
    label={`${kind.replaceAll('_', ' ')} parent ID`}
    class="mono"
    bind:value={parents[index]}
    placeholder={`${kind}_…`}
    {disabled}
    required
  />
{/each}
