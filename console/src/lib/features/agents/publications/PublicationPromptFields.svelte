<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import { emptyVariableRow, type PromptVariableType, type PublicationForm } from './form.js';

  type PartialCandidate = { id: string; name: string; project_id: string; revision_id?: string | null };

  let {
    form = $bindable(),
    currentId = '',
    availablePartials = []
  }: { form: PublicationForm; currentId?: string; availablePartials?: readonly PartialCandidate[] } = $props();

  let messagesContainerEl = $state<HTMLDivElement>();
  let variablesContainerEl = $state<HTMLDivElement>();
  let selectedPartialId = $state('');
  let selectedPartialRef = $state('production');

  const roleLabels: Record<PublicationForm['messages'][number]['role'], string> = {
    system: 'System',
    user: 'User',
    assistant: 'Assistant'
  };

  const variableTypeLabels: Record<PromptVariableType, string> = {
    string: 'String',
    integer: 'Integer',
    number: 'Number',
    boolean: 'Boolean',
    enum: 'Enum',
    array: 'String array'
  };

  const booleanDefaultLabels: Record<string, string> = { '': 'No default', true: 'true', false: 'false' };

  const requirementLabels: Record<'required' | 'optional', string> = { required: 'Required', optional: 'Optional' };

  const projectPartials = $derived(
    availablePartials.filter((item) => item.id !== currentId && (!form.project || item.project_id === form.project))
  );

  const partialOptions = $derived<Record<string, string>>({
    '': projectPartials.length > 0 ? 'Choose a prompt partial' : 'No project prompts available',
    ...Object.fromEntries(projectPartials.map((item) => [item.id, item.name]))
  });

  const selectedPartial = $derived(projectPartials.find((item) => item.id === selectedPartialId) ?? null);

  const partialTargetOptions = $derived<Record<string, string>>({
    production: '@production (label)',
    staging: '@staging (label)',
    ...(selectedPartial?.revision_id
      ? { revision: `@${selectedPartial.revision_id.slice(0, 8)} (pinned revision)` }
      : {})
  });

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

  function addVariable() {
    form.variables = [...form.variables, emptyVariableRow()];
  }

  function removeVariable(index: number, origin?: Element | null) {
    form.variables = form.variables.filter((_, i) => i !== index);
    void focusAfterRemoval({
      index,
      origin,
      container: () => variablesContainerEl,
      getItems: () => variablesContainerEl?.querySelectorAll<HTMLButtonElement>('[data-remove-variable]'),
      fallback: '[data-add-variable]'
    });
  }

  function insertPartial() {
    if (!selectedPartial) return;
    const target =
      selectedPartialRef === 'revision' && selectedPartial.revision_id
        ? selectedPartial.revision_id
        : selectedPartialRef === 'staging'
          ? 'staging'
          : 'production';
    const tag = `{{> ${selectedPartial.id}@${target}}}`;
    const lastIndex = form.messages.length - 1;
    if (lastIndex < 0) return;
    const currentContent = form.messages[lastIndex].content;
    const separator = currentContent && !currentContent.endsWith('\n') && !currentContent.endsWith(' ') ? '\n' : '';
    form.messages[lastIndex].content = `${currentContent}${separator}${tag}`;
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

<fieldset class="stack">
  <legend>Insert shared partial</legend>
  <div class="form-grid">
    <SelectField label="Partial prompt" options={partialOptions} bind:value={selectedPartialId} />
    <SelectField
      label="Target"
      options={partialTargetOptions}
      disabled={!selectedPartial}
      bind:value={selectedPartialRef}
    />
  </div>
  <div class="page-actions">
    <Button small data-insert-partial disabled={!selectedPartial} onclick={insertPartial}>Insert partial</Button>
  </div>
</fieldset>

<div class="stack" bind:this={variablesContainerEl}>
  {#each form.variables as variable, index (index)}
    <fieldset class="stack">
      <legend>Variable {index + 1}</legend>
      <div class="form-grid">
        <InputField label="Name" placeholder="tone" bind:value={variable.name} />
        <SelectField label="Type" options={variableTypeLabels} bind:value={variable.type} />
        <SelectField
          label="Requirement"
          options={requirementLabels}
          value={variable.required ? 'required' : 'optional'}
          onchange={(event) => (variable.required = event.currentTarget.value === 'required')}
        />
        {#if variable.type === 'boolean'}
          <SelectField label="Default value" options={booleanDefaultLabels} bind:value={variable.defaultValue} />
        {:else}
          <InputField
            label="Default value"
            placeholder={variable.type === 'array' ? 'item1, item2' : 'Optional default'}
            bind:value={variable.defaultValue}
          />
        {/if}
      </div>
      {#if variable.type === 'enum'}
        <InputField
          label="Allowed enum values (comma separated)"
          placeholder="formal, casual, concise"
          bind:value={variable.enumOptions}
        />
      {/if}
      <InputField label="Description" placeholder="Optional guidance for callers" bind:value={variable.description} />
      <div class="page-actions">
        <Button
          variant="quiet"
          small
          data-remove-variable
          srContext={variable.name || `${index + 1}`}
          onclick={(event) => removeVariable(index, event.currentTarget)}
        >
          Remove variable
        </Button>
      </div>
    </fieldset>
  {/each}
  <div class="page-actions">
    <Button small data-add-variable disabled={form.variables.length >= 256} onclick={addVariable}>Add variable</Button>
  </div>
</div>

<fieldset class="stack">
  <legend>Default generation parameters</legend>
  <div class="form-grid">
    <InputField label="Temperature" inputmode="decimal" bind:value={form.temperature} />
    <InputField label="Top P" inputmode="decimal" bind:value={form.topP} />
    <InputField label="Maximum output tokens" inputmode="numeric" bind:value={form.maxOutputTokens} />
  </div>
</fieldset>
<p class="section-help">
  Use {'{{name}}'} variables, {'{{#flag}}...{{/flag}}'} or {'{{^flag}}...{{/flag}}'} conditionals, {'{{#items}}{{.}}{{/items}}'}
  loops, and {'{{> publication_id@label}}'} partials.
</p>
