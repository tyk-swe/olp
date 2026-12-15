<script lang="ts">
  import FormField from '#lib/components/FormField.svelte';
  import type { ProviderDraft } from '../providerEditor';
  import { choiceDraft, groups, selectedChoice, type ProviderChoice } from './providerChoices';

  let {
    draft = $bindable(),
    choices,
    lockKind
  }: { draft: ProviderDraft; choices: ProviderChoice[]; lockKind: boolean } = $props();
  const selected = $derived(selectedChoice(choices, draft));
  function choose(id: string) {
    const choice = choices.find((option) => option.id === id);
    if (choice) draft = choiceDraft(choice, draft, selected?.label);
  }
</script>

<FormField label="Provider">
  {#snippet control(attributes)}
    <select
      {...attributes}
      disabled={lockKind}
      value={selected?.id}
      onchange={(event) => choose(event.currentTarget.value)}
    >
      {#each groups as label (label)}
        {@const options = choices.filter((choice) => choice.group === label)}
        {#if options.length}
          <optgroup {label}>
            {#each options as option (option.id)}
              <option value={option.id}>{option.label}</option>
            {/each}
          </optgroup>
        {/if}
      {/each}
    </select>
  {/snippet}
</FormField>
