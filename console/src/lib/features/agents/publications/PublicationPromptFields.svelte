<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import type { PublicationForm } from './form.js';

  let { form = $bindable() }: { form: PublicationForm } = $props();
  let messagesContainerEl = $state<HTMLDivElement>();

  const roleLabels: Record<PublicationForm['messages'][number]['role'], string> = {
    system: 'System',
    user: 'User',
    assistant: 'Assistant'
  };

  function removeMessage(index: number, origin?: Element | null) {
    form.messages = form.messages.filter((_, i) => i !== index);
    void focusAfterRemoval({
      index,
      origin,
      container: () => messagesContainerEl,
      getItems: () => messagesContainerEl?.querySelectorAll<HTMLButtonElement>('[data-remove-message]'),
      fallback: '[data-add-message]'
    });
  }
</script>

<div class="stack" bind:this={messagesContainerEl}>
  {#each form.messages as message, index (index)}
    <fieldset class="stack">
      <legend>Message {index + 1}</legend>
      <SelectField label="Role" options={roleLabels} bind:value={message.role} />
      <TextareaField label="Content" rows={4} bind:value={message.content} />
      <div class="page-actions">
        <Button
          variant="quiet"
          small
          data-remove-message
          disabled={form.messages.length <= 1}
          srContext={`${index + 1}`}
          onclick={(event) => removeMessage(index, event.currentTarget)}
        >
          Remove message
        </Button>
      </div>
    </fieldset>
  {/each}
  <div class="page-actions">
    <Button
      small
      data-add-message
      disabled={form.messages.length >= 256}
      onclick={() => (form.messages = [...form.messages, { role: 'user', content: '' }])}
    >
      Add message
    </Button>
  </div>
</div>
<InputField label="Required variables (comma separated)" bind:value={form.variables} />
<InputField label="Optional variables (comma separated)" bind:value={form.optionalVariables} />
<fieldset class="stack">
  <legend>Default generation parameters</legend>
  <div class="form-grid">
    <InputField label="Temperature" inputmode="decimal" bind:value={form.temperature} />
    <InputField label="Top P" inputmode="decimal" bind:value={form.topP} />
    <InputField label="Maximum output tokens" inputmode="numeric" bind:value={form.maxOutputTokens} />
  </div>
</fieldset>
<p class="section-help">
  Use {'{{name}}'} variables. Omitted optional variables render as empty text. Default parameters apply when omitted.
</p>
