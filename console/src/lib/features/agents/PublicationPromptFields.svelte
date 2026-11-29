<script lang="ts">
  import type { PublicationForm } from './form.js';

  let { form = $bindable() }: { form: PublicationForm } = $props();

  const roleLabels: Record<
    PublicationForm['messages'][number]['role'],
    string
  > = { system: 'System', user: 'User', assistant: 'Assistant' };
</script>

<label class="form-field">
  Prompt format <select bind:value={form.promptMode}>
    <option value="template">Single template</option>
    <option value="messages">Role-structured messages</option>
  </select>
</label>
{#if form.promptMode === 'template'}
  <label class="form-field">
    Template <textarea bind:value={form.template} maxlength="65536" rows="10"
    ></textarea>
  </label>
{:else}
  {#each form.messages as message, index (index)}
    <fieldset>
      <legend>Message {index + 1}</legend>
      <label class="form-field">
        Role <select bind:value={message.role}>
          {#each Object.entries(roleLabels) as [value, label] (value)}
            <option {value}>{label}</option>
          {/each}
        </select>
      </label>
      <label class="form-field">
        Content <textarea
          bind:value={message.content}
          maxlength="65536"
          rows="4"></textarea>
      </label>
      <div class="page-actions">
        <button
          class="button button-quiet button-sm"
          type="button"
          disabled={form.messages.length <= 1}
          onclick={() =>
            (form.messages = form.messages.filter((_, i) => i !== index))}
        >
          Remove message
        </button>
      </div>
    </fieldset>
  {/each}
  <div class="page-actions">
    <button
      class="button button-secondary button-sm"
      type="button"
      disabled={form.messages.length >= 256}
      onclick={() =>
        (form.messages = [...form.messages, { role: 'user', content: '' }])}
    >
      Add message
    </button>
  </div>
{/if}
<label class="form-field">
  String variables (comma separated) <input bind:value={form.variables} />
</label>
<fieldset>
  <legend>Default generation parameters</legend>
  <div class="form-grid">
    <label class="form-field">
      Temperature <input
        inputmode="decimal"
        pattern="([01](\.[0-9]+)?|2(\.0+)?)"
        bind:value={form.temperature}
      />
    </label><label class="form-field">
      Top P <input
        inputmode="decimal"
        pattern="(0(\.[0-9]+)?|1(\.0+)?)"
        bind:value={form.topP}
      />
    </label><label class="form-field">
      Maximum output tokens <input
        inputmode="numeric"
        pattern="[1-9][0-9]*"
        bind:value={form.maxOutputTokens}
      />
    </label>
  </div>
</fieldset>
<p class="section-help">
  Use simple {'{{name}}'} variables only. Rendered prompts and variable values are
  not stored here. Defaults apply only when the request does not set a value.
</p>

<style>
  fieldset {
    display: grid;
    gap: 1rem;
    min-width: 0;
    margin: 0;
    padding: 0;
  }
  legend {
    margin-bottom: 0.75rem;
    font-weight: 600;
  }
</style>
