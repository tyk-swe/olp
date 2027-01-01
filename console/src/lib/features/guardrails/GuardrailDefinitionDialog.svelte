<script lang="ts">
  import { untrack } from 'svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import { hasChanges } from '#lib/editing/unsavedChanges.js';
  import { errorMessage } from '#lib/management/http.js';
  import { GUARDRAIL_TYPE_OPTION_GROUPS } from '#lib/domain/guardrails/labels.js';
  import type { Definition } from '#lib/domain/guardrails/api.js';
  import CredentialsPanel from './CredentialsPanel.svelte';
  import { activateDefinition, saveDefinition as saveDefinitionAPI, type Credential } from './api';
  import {
    definitionServerFields,
    definitionTemplate,
    externalDefinition,
    mergeGuardrailConfig,
    PII_CATEGORIES,
    readGuardrailConfig,
    readRegexRules,
    readStringList,
    SECRET_CATEGORIES,
    validateDefinition,
    type DefinitionDraft,
    type DefinitionField,
    type RegexRule
  } from './definitionDraft';

  let {
    refresh,
    definitionEditor,
    selected = $bindable(),
    projects,
    credentials,
    draft = $bindable(),
    onClose
  }: {
    refresh: (current: () => boolean) => Promise<void>;
    definitionEditor: number;
    selected: Definition | null;
    projects: readonly { id: string; name: string }[];
    credentials: Credential[];
    draft: DefinitionDraft;
    onClose: () => void;
  } = $props();

  const id = $props.id();
  const egressErrorId = `${id}-egress-error`;
  const activationNoticeId = `${id}-activation-notice`;
  const saveMutation = useMutation<DefinitionField>();
  const activateMutation = useMutation();
  const busy = $derived(saveMutation.busy || activateMutation.busy);
  let baseline = $state.raw<DefinitionDraft>(untrack(() => $state.snapshot(draft)));
  let lastEditor = untrack(() => definitionEditor);
  $effect(() => {
    if (definitionEditor !== lastEditor) {
      lastEditor = definitionEditor;
      baseline = $state.snapshot(draft);
    }
  });
  const dirty = $derived(hasChanges(baseline, $state.snapshot(draft)));
  const error = $derived(saveMutation.error || activateMutation.error);
  const external = $derived(externalDefinition(draft.type));
  const credentialOptions = $derived(
    credentials
      .filter((item) => item.project_id === draft.project)
      .map((item) => ({ value: item.id, label: item.name }))
  );
  const onErrorOptions = [
    { value: 'fail_closed', label: 'Block the request' },
    { value: 'fail_open', label: 'Continue and record the failure' }
  ] as const;

  let newWord = $state('');
  let previousType = $state<Definition['type'] | null>(null);
  let wordChipsEl = $state<HTMLDivElement>();
  let wordInputEl = $state<HTMLInputElement>();
  let ruleListEl = $state<HTMLDivElement>();
  let addRuleContainerEl = $state<HTMLDivElement>();

  const config = $derived(readGuardrailConfig(draft.configuration));
  const configInvalid = $derived(Boolean(draft.configuration.trim()) && config === null);
  const words = $derived(readStringList(config, 'words'));
  const regexRules = $derived(readRegexRules(config));
  const categories = $derived(readStringList(config, 'categories'));
  const template = $derived(definitionTemplate(draft.type));
  const hasStructuredForm = $derived(
    draft.type === 'builtin.keywords' ||
      draft.type === 'builtin.regex' ||
      draft.type === 'builtin.pii' ||
      draft.type === 'builtin.secrets' ||
      draft.type === 'builtin.tools' ||
      external
  );

  function updateConfig(patch: Record<string, unknown>) {
    draft.configuration = mergeGuardrailConfig(draft.configuration, patch);
  }

  function handleTypeChange(nextType: Definition['type']) {
    if (!selected) {
      const prev = previousType ?? draft.type;
      if (!draft.configuration.trim() || draft.configuration.trim() === definitionTemplate(prev).trim()) {
        draft.configuration = definitionTemplate(nextType);
      }
    }
    previousType = nextType;
    draft.type = nextType;
  }

  function addWord() {
    const word = newWord.trim();
    if (!word) return;
    if (!words.includes(word)) updateConfig({ words: [...words, word] });
    newWord = '';
  }

  function removeWord(word: string, origin?: Element | null) {
    const index = words.indexOf(word);
    if (index === -1) return;
    updateConfig({ words: words.filter((item) => item !== word) });
    void focusAfterRemoval({
      index,
      origin,
      getItems: () => wordChipsEl?.querySelectorAll<HTMLButtonElement>('.chip-remove'),
      fallback: () => wordInputEl
    });
  }

  function updateRegexRules(nextRules: RegexRule[]) {
    updateConfig({
      rules: nextRules.map((rule) => ({
        id: rule.id,
        pattern: rule.pattern,
        ...(rule.replacement ? { replacement: rule.replacement } : {})
      }))
    });
  }

  function addRegexRule() {
    updateRegexRules([...regexRules, { id: `rule_${regexRules.length + 1}`, pattern: '' }]);
  }

  function removeRegexRule(index: number, origin?: Element | null) {
    updateRegexRules(regexRules.filter((_, idx) => idx !== index));
    void focusAfterRemoval({
      index,
      origin,
      getItems: () => ruleListEl?.querySelectorAll<HTMLButtonElement>('[data-rule-remove]'),
      fallback: () => addRuleContainerEl?.querySelector<HTMLButtonElement>('button')
    });
  }

  function toggleCategory(category: string, checked: boolean) {
    const next = checked ? [...new Set([...categories, category])] : categories.filter((item) => item !== category);
    updateConfig({ categories: next.length ? next : undefined });
  }

  function parseCsv(text: string): string[] | undefined {
    const items = text
      .split(',')
      .map((item) => item.trim())
      .filter(Boolean);
    return items.length ? items : undefined;
  }

  async function saveDefinition(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    if (busy) return;
    activateMutation.dismiss();
    const form = event.currentTarget;
    const input = $state.snapshot(draft);
    const checked = validateDefinition(input);
    if (!saveMutation.check(checked)) return focusFormError(form);
    const editor = definitionEditor;
    const accepted = await saveMutation.submit(
      {
        selected,
        project: input.project,
        type: input.type,
        body: {
          name: input.name,
          configuration: {
            ...checked.value,
            ...(externalDefinition(input.type)
              ? { content_egress: input.egress, ...(input.credentialID ? { credential_ref: input.credentialID } : {}) }
              : {})
          },
          timeout_ms: input.timeout,
          on_error: input.onError
        }
      },
      (value, requestId) => saveDefinitionAPI(value.selected, value.project, value.type, value.body, requestId),
      async (saved, current) => {
        if (!current()) return;
        if (editor === definitionEditor) {
          selected = saved;
          baseline = $state.snapshot(draft);
          notify('Draft saved. Activate it when it is ready');
        }
        await refresh(current);
      },
      { key: 'definition', serverFields: definitionServerFields, failure: (cause) => errorMessage(cause) }
    );
    if (!accepted) await focusFormError(form);
  }

  async function activateDefinitionRevision(close: () => void) {
    const definition = selected;
    if (!definition || busy || dirty) return;
    saveMutation.dismiss();
    let activated = false;
    await activateMutation.submit(
      definition,
      (input, requestId) => activateDefinition(input, requestId),
      async (_, current) => {
        if (!current()) return;
        activated = true;
        notify('Check activated');
        await refresh(current);
      },
      { key: 'activate', failure: (cause) => errorMessage(cause) }
    );
    if (activated) close();
  }
</script>

<FormDialog
  title={selected ? selected.name : 'New check'}
  description={selected ? `Revision ${selected.revision}` : undefined}
  placement="side"
  size="wide"
  requiredLegend
  {dirty}
  {busy}
  {onClose}
>
  {#snippet children(close)}
    <form class="form-grid" onsubmit={saveDefinition}>
      <InputField
        full
        label="Name"
        error={saveMutation.fieldErrors.name}
        required
        maxlength={100}
        bind:value={draft.name}
      />
      <SelectField
        label="Project"
        error={saveMutation.fieldErrors.project}
        required
        disabled={!!selected}
        placeholder="Choose a project"
        options={projects.map((value) => ({ value: value.id, label: value.name }))}
        bind:value={draft.project}
      />
      <SelectField
        label="Type"
        groups={GUARDRAIL_TYPE_OPTION_GROUPS}
        disabled={!!selected}
        value={draft.type}
        onchange={(event) => handleTypeChange(event.currentTarget.value as Definition['type'])}
      />

      {#if hasStructuredForm}
        <section class="settings-card full" aria-labelledby="{id}-settings-heading">
          {#if draft.type === 'builtin.keywords'}
            <h3 id="{id}-settings-heading">Keyword check settings</h3>
            {#if configInvalid}
              <p class="settings-hint">Fix the JSON in Edit as JSON to resume editing fields here.</p>
            {:else}
              <div class="field-group">
                <label for="{id}-word-input">Blocked words</label>
                {#if words.length}
                  <div class="chip-list" bind:this={wordChipsEl}>
                    {#each words as word (word)}
                      <span class="chip">
                        <span>{word}</span>
                        <button
                          type="button"
                          class="chip-remove target-hit-area"
                          aria-label={`Remove ${word}`}
                          disabled={busy}
                          onclick={(event) => removeWord(word, event.currentTarget)}
                        >
                          ×
                        </button>
                      </span>
                    {/each}
                  </div>
                {/if}
                <div class="chip-add">
                  <input
                    id="{id}-word-input"
                    bind:this={wordInputEl}
                    type="text"
                    placeholder="Add a word and press Enter"
                    disabled={busy}
                    bind:value={newWord}
                    onkeydown={(event) => {
                      if (event.key === 'Enter') {
                        event.preventDefault();
                        addWord();
                      }
                    }}
                  />
                  <Button small busy={false} disabled={busy || !newWord.trim()} onclick={addWord}>Add</Button>
                </div>
              </div>
              <CheckField
                label="Match inside words (substrings)"
                checked={config?.substrings === true}
                disabled={busy}
                onchange={(event) => updateConfig({ substrings: event.currentTarget.checked || undefined })}
              />
              <InputField
                label="Redaction replacement"
                placeholder="[REDACTED]"
                value={typeof config?.replacement === 'string' ? config.replacement : ''}
                disabled={busy}
                oninput={(event) => updateConfig({ replacement: event.currentTarget.value || undefined })}
              />
            {/if}
          {:else if draft.type === 'builtin.regex'}
            <h3 id="{id}-settings-heading">Regex check settings</h3>
            {#if configInvalid}
              <p class="settings-hint">Fix the JSON in Edit as JSON to resume editing fields here.</p>
            {:else}
              <div class="rule-list" bind:this={ruleListEl}>
                {#each regexRules as rule, index (index)}
                  <div class="rule-row">
                    <InputField
                      label="Rule ID"
                      class="mono"
                      value={rule.id}
                      disabled={busy}
                      oninput={(event) =>
                        updateRegexRules(
                          regexRules.map((item, idx) =>
                            idx === index ? { ...item, id: event.currentTarget.value } : item
                          )
                        )}
                    />
                    <InputField
                      label="Pattern"
                      class="mono"
                      value={rule.pattern}
                      disabled={busy}
                      oninput={(event) =>
                        updateRegexRules(
                          regexRules.map((item, idx) =>
                            idx === index ? { ...item, pattern: event.currentTarget.value } : item
                          )
                        )}
                    />
                    <InputField
                      label="Replacement"
                      placeholder="[REDACTED]"
                      value={rule.replacement ?? ''}
                      disabled={busy}
                      oninput={(event) =>
                        updateRegexRules(
                          regexRules.map((item, idx) =>
                            idx === index ? { ...item, replacement: event.currentTarget.value || undefined } : item
                          )
                        )}
                    />
                    <Button
                      busy={false}
                      small
                      variant="quiet"
                      data-rule-remove
                      aria-label={`Remove rule ${index + 1}`}
                      disabled={busy}
                      onclick={(event) => removeRegexRule(index, event.currentTarget)}
                    >
                      Remove
                    </Button>
                  </div>
                {/each}
              </div>
              <div bind:this={addRuleContainerEl}>
                <Button small busy={false} disabled={busy} onclick={addRegexRule}>Add rule</Button>
              </div>
            {/if}
          {:else if draft.type === 'builtin.pii' || draft.type === 'builtin.secrets'}
            <h3 id="{id}-settings-heading">
              {draft.type === 'builtin.pii' ? 'PII check settings' : 'Secrets check settings'}
            </h3>
            {#if configInvalid}
              <p class="settings-hint">Fix the JSON in Edit as JSON to resume editing fields here.</p>
            {:else}
              <fieldset class="category-grid" disabled={busy}>
                <legend>Categories (leave all unchecked for all built-in categories)</legend>
                {#each draft.type === 'builtin.pii' ? PII_CATEGORIES : SECRET_CATEGORIES as category (category)}
                  <CheckField
                    label={category}
                    checked={categories.includes(category)}
                    onchange={(event) => toggleCategory(category, event.currentTarget.checked)}
                  />
                {/each}
              </fieldset>
              <InputField
                label="Redaction replacement"
                placeholder="[REDACTED]"
                value={typeof config?.replacement === 'string' ? config.replacement : ''}
                disabled={busy}
                oninput={(event) => updateConfig({ replacement: event.currentTarget.value || undefined })}
              />
            {/if}
          {:else if draft.type === 'builtin.tools'}
            <h3 id="{id}-settings-heading">Tool check settings</h3>
            {#if configInvalid}
              <p class="settings-hint">Fix the JSON in Edit as JSON to resume editing fields here.</p>
            {:else}
              <div class="tool-fields">
                <InputField
                  label="Allowed tools"
                  placeholder="search, fetch_doc"
                  value={readStringList(config, 'allow').join(', ')}
                  disabled={busy}
                  oninput={(event) => updateConfig({ allow: parseCsv(event.currentTarget.value) })}
                />
                <InputField
                  label="Denied tools"
                  placeholder="delete_resource, drop_table"
                  value={readStringList(config, 'deny').join(', ')}
                  disabled={busy}
                  oninput={(event) => updateConfig({ deny: parseCsv(event.currentTarget.value) })}
                />
                <InputField
                  label="Privileged tools"
                  placeholder="run_migration"
                  value={readStringList(config, 'privileged').join(', ')}
                  disabled={busy}
                  oninput={(event) => updateConfig({ privileged: parseCsv(event.currentTarget.value) })}
                />
                <InputField
                  label="Untrusted tools"
                  placeholder="web_browse"
                  value={readStringList(config, 'untrusted').join(', ')}
                  disabled={busy}
                  oninput={(event) => updateConfig({ untrusted: parseCsv(event.currentTarget.value) })}
                />
              </div>
            {/if}
          {:else if external}
            <h3 id="{id}-settings-heading">External endpoint settings</h3>
            {#if configInvalid}
              <p class="settings-hint">Fix the JSON in Edit as JSON to resume editing fields here.</p>
            {:else}
              <InputField
                label="Endpoint URL"
                type="url"
                placeholder="https://guardrail.example.com/evaluate"
                value={typeof config?.endpoint === 'string' ? config.endpoint : ''}
                disabled={busy}
                oninput={(event) => updateConfig({ endpoint: event.currentTarget.value.trim() || undefined })}
              />
            {/if}
          {/if}
        </section>
      {/if}

      <div class="full">
        <Advanced label="Edit as JSON" open={!hasStructuredForm || configInvalid} defer={false}>
          {#if hasStructuredForm}
            <p class="settings-hint">Optional advanced JSON view synced with the fields above.</p>
          {/if}
          <JsonField
            full
            label="Configuration (JSON)"
            rootType="object"
            required
            rows={8}
            {template}
            disabled={busy}
            bind:value={draft.configuration}
          />
        </Advanced>
      </div>

      {#if external}
        <SelectField
          full
          label="Credential"
          placeholder="Use configuration reference"
          options={credentialOptions}
          bind:value={draft.credentialID}
        />
        <div class="replacement">
          <Button
            disabled={!draft.project}
            aria-expanded={draft.creatingCredential}
            onclick={() => {
              draft.creatingCredential = !draft.creatingCredential;
            }}
          >
            Create replacement credential
          </Button>
        </div>
        <div class="full">
          <CheckField
            required
            aria-invalid={saveMutation.fieldErrors.egress ? 'true' : undefined}
            aria-describedby={saveMutation.fieldErrors.egress ? egressErrorId : undefined}
            bind:checked={draft.egress}
          >
            I acknowledge that this guardrail sends inspected content to its configured endpoint.
          </CheckField>
          <FieldError id={egressErrorId} message={saveMutation.fieldErrors.egress} />
        </div>
      {/if}
      <InputField
        label="Timeout (milliseconds)"
        error={saveMutation.fieldErrors.timeout}
        type="number"
        min={1}
        max={300000}
        required
        bind:value={draft.timeout}
      />
      <SelectField label="On evaluation error" options={onErrorOptions} bind:value={draft.onError} />
      <FormErrorSummary full message={error} />
      {#if selected && dirty}
        <div id={activationNoticeId} class="full">
          <Callout tone="warning">Unsaved changes. Save the draft to create a new revision before activating.</Callout>
        </div>
      {/if}
      <FormActions sticky submit="Save draft" busy={saveMutation.busy} disabled={busy}>
        {#if selected}<Button
            busy={activateMutation.busy}
            disabled={busy || dirty}
            aria-describedby={dirty ? activationNoticeId : undefined}
            onclick={() => activateDefinitionRevision(close)}
          >
            Activate revision {selected.revision}
          </Button>{/if}
      </FormActions>
    </form>
    {#if draft.creatingCredential}<CredentialsPanel
        {projects}
        projectID={draft.project}
        oncreated={(id) => {
          draft.credentialID = id;
          draft.creatingCredential = false;
        }}
      />{/if}
  {/snippet}
</FormDialog>

<style>
  .replacement,
  .full {
    grid-column: 1 / -1;
  }

  .replacement {
    justify-self: start;
  }

  .settings-card {
    display: grid;
    gap: 0.875rem;
    padding: 1rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface);
  }

  .settings-card h3 {
    margin: 0;
    font-size: var(--text-body);
    font-weight: 600;
  }

  .settings-hint {
    margin: 0;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .field-group {
    display: grid;
    gap: 0.5rem;
  }

  .field-group label {
    font-size: var(--text-body-sm);
    font-weight: 500;
  }

  .chip-list {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
  }

  .chip {
    display: inline-flex;
    align-items: center;
    gap: 0.375rem;
    padding: 0.25rem 0.5rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
    font-size: var(--text-control-sm);
    font-weight: 500;
  }

  .chip-remove {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    padding: 0 0.125rem;
    color: var(--foreground-muted);
    font-size: 1rem;
    line-height: 1;
  }

  .chip-remove:hover {
    color: var(--foreground);
  }

  .chip-add {
    display: flex;
    align-items: center;
    gap: 0.5rem;
  }

  .chip-add input {
    flex: 1;
    min-width: 0;
  }

  .rule-list {
    display: grid;
    gap: 0.75rem;
  }

  .rule-row {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr)) auto;
    align-items: end;
    gap: 0.5rem;
  }

  .category-grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(11rem, 1fr));
    gap: 0.5rem;
  }

  .category-grid legend {
    margin-bottom: 0.5rem;
    font-size: var(--text-body-sm);
    font-weight: 500;
  }

  .tool-fields {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(12rem, 1fr));
    gap: 0.75rem;
  }

  form > :global(.form-actions) {
    grid-column: 1 / -1;
  }
</style>
