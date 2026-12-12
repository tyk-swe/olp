<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import type { PublicationForm } from './form.js';

  let { form = $bindable() }: { form: PublicationForm } = $props();

  const roleLabels: Record<PublicationForm['messages'][number]['role'], string> = {
    system: 'System',
    user: 'User',
    assistant: 'Assistant'
  };
</script>

{#each form.messages as message, index (index)}
  <fieldset class="stack">
    <legend>Message {index + 1}</legend>
    <SelectField label="Role" options={roleLabels} bind:value={message.role} />
    <TextareaField label="Content" maxlength={65536} rows={4} bind:value={message.content} />
    <div class="page-actions">
      <Button
        variant="quiet"
        small
        disabled={form.messages.length <= 1}
        onclick={() => (form.messages = form.messages.filter((_, i) => i !== index))}
      >
        Remove message
      </Button>
    </div>
  </fieldset>
{/each}
<div class="page-actions">
  <Button
    small
    disabled={form.messages.length >= 256}
    onclick={() => (form.messages = [...form.messages, { role: 'user', content: '' }])}
  >
    Add message
  </Button>
</div>
<InputField label="String variables (comma separated)" bind:value={form.variables} />
<fieldset class="stack">
  <legend>Default generation parameters</legend>
  <div class="form-grid">
    <InputField
      label="Temperature"
      inputmode="decimal"
      pattern="([01](\.[0-9]+)?|2(\.0+)?)"
      bind:value={form.temperature}
    />
    <InputField label="Top P" inputmode="decimal" pattern="(0(\.[0-9]+)?|1(\.0+)?)" bind:value={form.topP} />
    <InputField
      label="Maximum output tokens"
      inputmode="numeric"
      pattern="[1-9][0-9]*"
      bind:value={form.maxOutputTokens}
    />
  </div>
</fieldset>
<p class="section-help">
  Use simple {'{{name}}'} variables only. Rendered prompts and variable values are not stored here. Defaults apply only when
  the request does not set a value.
</p>

<style>
  legend {
    margin-bottom: 0.75rem;
    font-weight: 600;
  }
</style>
