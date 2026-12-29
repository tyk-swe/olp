<script lang="ts">
  import { page } from '$app/state';
  import PlanPreview from './PlanPreview.svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import { useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { FIELDS, SECTION_COPY, SECTIONS } from '#lib/copy/glossary.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
  import { formProblem } from '#lib/editing/validation.js';
  import { captureResult, readResult } from '#lib/editing/result.js';
  import { parseNativeJSON, stringifyNativeJSON } from '#lib/nativeJson.js';
  import { ApiProblem, errorMessage } from '#lib/management/http.js';
  import { downloadBlob } from '#lib/download.js';
  import {
    applyConfiguration,
    exportConfiguration,
    grantEnrollments,
    importLiteLLMConfiguration,
    importPortkeyConfiguration,
    missingSecretBindings,
    pinningProviders,
    planConfiguration,
    type ConfigurationDocument,
    type ConfigurationPlan,
    type ConfigurationPlanItem,
    type LiteLLMImportResponse,
    type LiteLLMImportWarning,
    type PortkeyImportResponse,
    type PortkeyImportWarning
  } from '#lib/features/settings/configuration/api.js';
  import { parseBindingInputs, type BindingField } from './bindings.js';
  import { invalidatePostApplyQueries } from './cacheInvalidation.js';

  type ImportFormat = 'json' | 'litellm' | 'portkey';
  type TranslationResponse = LiteLLMImportResponse | PortkeyImportResponse;
  type TranslationWarning = LiteLLMImportWarning | PortkeyImportWarning;
  const importFormatItems = [
    { value: 'json', label: 'Native JSON' },
    { value: 'litellm', label: 'LiteLLM config.yaml' },
    { value: 'portkey', label: 'Portkey config.json' }
  ] as const;
  type ConfigField = 'artifact' | BindingField;

  function formatFromQuery(value: string | null): ImportFormat {
    if (value === 'litellm' || value === 'portkey') return value;
    return 'json';
  }

  const queryClient = useQueryClient();
  const exportAction = useAction();
  const translateAction = useAction();
  const planAction = useAction<ConfigField>();
  let exportDigest = $state('');
  let exportedJSON = $state('');
  let importFormat = $state<ImportFormat>(formatFromQuery(page.url.searchParams.get('format')));
  let lastRequestedFormat = page.url.searchParams.get('format');
  let uploadedFileName = $state('');
  let artifact = $state('');
  let artifactDocument = $state.raw<ConfigurationDocument | null>(null);
  let translation = $state.raw<TranslationResponse | null>(null);
  let plan = $state<ConfigurationPlan | null>(null);
  let secrets = $state<Record<string, string>>({});
  let externalBindingsJSON = $state('');
  let codeBindingsJSON = $state('');
  let applyResult = $state<'staged' | ''>('');
  const applyMutation = useMutation<ConfigField>();
  const busy = $derived(applyMutation.busy || planAction.busy || translateAction.busy);
  const error = $derived(applyMutation.error || planAction.error || translateAction.error || exportAction.error);
  const hasSecretBindings = $derived(Object.values(secrets).some((value) => value.trim().length > 0));
  const hasUnsavedWork = $derived(
    applyResult !== 'staged' &&
      (artifact.trim().length > 0 ||
        Boolean(artifactDocument) ||
        Boolean(plan) ||
        hasSecretBindings ||
        externalBindingsJSON.trim().length > 0 ||
        codeBindingsJSON.trim().length > 0)
  );
  guardUnsavedChanges(() => hasUnsavedWork);
  const artifactError = $derived(planAction.fieldErrors.artifact);
  const externalBindingsError = $derived(
    applyMutation.fieldErrors.externalBindings || planAction.fieldErrors.externalBindings
  );
  const codeBindingsError = $derived(applyMutation.fieldErrors.codeBindings || planAction.fieldErrors.codeBindings);
  let artifactRevision = 0;
  const captureOwner = usePrincipalLifetime(() => {
    retireArtifact();
    artifact = '';
    uploadedFileName = '';
    exportedJSON = exportDigest = '';
    applyResult = '';
  });

  $effect(() => {
    const next = page.url.searchParams.get('format');
    if (next === lastRequestedFormat) return;
    lastRequestedFormat = next;
    if ((next === 'litellm' || next === 'portkey') && !busy && importFormat !== next) {
      importFormat = next;
      retireArtifact();
    }
  });

  function clearErrors() {
    exportAction.dismiss();
    translateAction.dismiss();
    planAction.dismiss();
    applyMutation.dismiss();
  }

  async function loadExport() {
    translateAction.dismiss();
    planAction.dismiss();
    applyMutation.dismiss();
    await exportAction.run(
      () => exportConfiguration(),
      (value) => {
        exportDigest = value.digest;
        exportedJSON = stringifyNativeJSON(value.document, 2);
      }
    );
  }

  function downloadExport() {
    if (!exportedJSON) return;
    const blob = new Blob([exportedJSON], { type: 'application/json' });
    downloadBlob(blob, 'openllmproxy-configuration.json');
  }

  function retireBindingPlan() {
    plan = null;
    applyResult = '';
    planAction.dismiss();
    applyMutation.dismiss();
  }

  function retireArtifact() {
    artifactRevision += 1;
    clearErrors();
    applyResult = '';
    plan = null;
    translation = null;
    // Secret bindings answer the artifact they were entered for. OLP refuses
    // one this artifact doesn't take, such as for a slot a grant now backs.
    applyMutation.reset();
    secrets = {};
    externalBindingsJSON = '';
    codeBindingsJSON = '';
    artifactDocument = null;
  }

  function selectFormat(next: ImportFormat) {
    if (busy || importFormat === next) return;
    importFormat = next;
    retireArtifact();
    if (next === 'json' && artifact.trim()) {
      parseArtifact();
    }
  }

  function parseArtifact() {
    retireArtifact();
    if (importFormat !== 'json') return;
    const parsed = captureResult(() => parseNativeJSON(artifact) as ConfigurationDocument);
    if (parsed.ok) artifactDocument = parsed.value;
    else {
      artifactDocument = null;
      plan = null;
      planAction.check({
        ok: false,
        fieldErrors: { artifact: SECTION_COPY.configurationImportExport.invalidJsonError }
      });
    }
  }

  async function translateArtifact(
    raw: string,
    format: Exclude<ImportFormat, 'json'>
  ): Promise<ConfigurationDocument | null> {
    const isCurrent = captureOwner();
    const revision = artifactRevision;
    exportAction.dismiss();
    planAction.dismiss();
    applyMutation.dismiss();
    applyResult = '';
    let translatedDoc: ConfigurationDocument | null = null;
    const ok = await translateAction.run(
      () => (format === 'portkey' ? importPortkeyConfiguration(raw) : importLiteLLMConfiguration(raw)),
      (value) => {
        if (!isCurrent() || artifactRevision !== revision) return;
        translation = value;
        artifactDocument = value.document;
        translatedDoc = value.document;
      },
      { failure: (cause) => (isCurrent() && artifactRevision === revision ? errorMessage(cause) : '') }
    );
    if (!ok && isCurrent() && artifactRevision === revision) {
      translation = null;
      artifactDocument = null;
      plan = null;
    }
    return translatedDoc;
  }

  async function upload(event: Event) {
    const input = event.currentTarget as HTMLInputElement;
    const file = input.files?.[0];
    if (!file) return;
    const isCurrent = captureOwner();
    const lowerName = file.name.toLowerCase();
    if (lowerName.endsWith('.yaml') || lowerName.endsWith('.yml')) {
      importFormat = 'litellm';
    } else if (lowerName.endsWith('.json') && importFormat !== 'portkey') {
      importFormat = 'json';
    }
    retireArtifact();
    artifact = '';
    uploadedFileName = '';
    const revision = artifactRevision;
    const result = await readResult(() => file.text());
    input.value = '';
    if (!isCurrent() || artifactRevision !== revision) return;
    if (!result.ok) {
      planAction.check(formProblem(errorMessage(result.error)));
      return;
    }
    uploadedFileName = file.name;
    artifact = result.value;
    if (importFormat === 'litellm' || importFormat === 'portkey') {
      await translateArtifact(artifact, importFormat);
    } else {
      parseArtifact();
    }
  }

  async function runPlan() {
    if (busy) return;
    let planned = artifactDocument;
    if ((importFormat === 'litellm' || importFormat === 'portkey') && !planned) {
      if (!artifact.trim()) return;
      planned = await translateArtifact(artifact, importFormat);
      if (!planned) return;
    }
    if (!planned) return;
    // A plan answers the document it reviewed; one that arrives after the
    // artifact changed must not enable Apply for the new document.
    const currentDoc = planned;
    exportAction.dismiss();
    applyMutation.dismiss();
    applyResult = '';
    const checked = parseBindingInputs(secrets, externalBindingsJSON, codeBindingsJSON);
    if (!planAction.check(checked)) return;
    const succeeded = await planAction.run(
      () =>
        planConfiguration(
          currentDoc,
          checked.value.secretBindings,
          undefined,
          checked.value.externalBindings,
          checked.value.codeBindings
        ),
      (value) => {
        if (artifactDocument !== currentDoc) return;
        plan = value;
      },
      { failure: (cause) => (artifactDocument === currentDoc ? errorMessage(cause) : '') }
    );
    if (!succeeded && artifactDocument === currentDoc) plan = null;
  }

  async function apply() {
    if (busy || !artifactDocument) return;
    const applied = artifactDocument;
    const isCurrent = captureOwner();
    exportAction.dismiss();
    planAction.dismiss();
    applyResult = '';
    const inputs = parseBindingInputs(secrets, externalBindingsJSON, codeBindingsJSON);
    if (!applyMutation.check(inputs)) return;
    await applyMutation.submit(
      { document: applied, ...inputs.value },
      (submission, requestId) =>
        applyConfiguration(
          submission.document,
          submission.secretBindings,
          requestId,
          undefined,
          submission.externalBindings,
          submission.codeBindings
        ).catch(async (problem: unknown) => {
          if (
            isCurrent() &&
            artifactDocument === applied &&
            problem instanceof ApiProblem &&
            problem.problem.status === 409
          ) {
            const replanned = await readResult(() =>
              planConfiguration(
                applied,
                submission.secretBindings,
                undefined,
                submission.externalBindings,
                submission.codeBindings
              )
            );
            if (isCurrent() && artifactDocument === applied && replanned.ok) plan = replanned.value;
          }
          return Promise.reject(problem);
        }),
      async (result, current) => {
        if (!current() || artifactDocument !== applied) return;
        plan = result;
        applyResult = 'staged';
        await invalidatePostApplyQueries(queryClient);
      },
      { key: 'apply', failure: (cause) => (isCurrent() && artifactDocument === applied ? errorMessage(cause) : '') }
    );
  }

  const translatedCredentials = $derived(translation?.required_credentials ?? []);
  const translatedCredentialRefs = $derived(translatedCredentials.map((slot) => slot.credential_ref));
  const requiredSecrets = $derived(
    plan ? missingSecretBindings(plan).filter((ref) => !translatedCredentialRefs.includes(ref)) : []
  );
  const enrollments = $derived(plan ? grantEnrollments(plan) : []);
  const actions = $derived(plan?.actions.filter((item) => item.action !== 'enroll') ?? []);
  const canPlan = $derived(Boolean(artifactDocument) || (importFormat !== 'json' && artifact.trim().length > 0));
  const hasAdvancedBindings = $derived(externalBindingsJSON.trim().length > 0 || codeBindingsJSON.trim().length > 0);
  const hasInvalidAdvancedBindings = $derived.by(() => {
    if (!hasAdvancedBindings) return false;
    return !parseBindingInputs({}, externalBindingsJSON, codeBindingsJSON).ok;
  });
  const advancedBindingsOpen = $derived(hasAdvancedBindings || hasInvalidAdvancedBindings);

  const translationSummary = $derived.by(() => {
    if (!translation) return '';
    const providers = translation.document.providers.length;
    const routes = translation.document.routes.length;
    const warnings = translation.warnings.length;
    const parts = [
      `${providers} ${providers === 1 ? 'provider' : 'providers'}`,
      `${routes} ${routes === 1 ? 'route' : 'routes'} mapped`
    ];
    if (warnings > 0) {
      const skipped = translation.warnings.every((w) => w.code === 'unsupported_key');
      parts.push(
        skipped
          ? `${warnings} ${warnings === 1 ? 'unsupported key skipped' : 'unsupported keys skipped'}`
          : `${warnings} ${warnings === 1 ? 'warning' : 'warnings'}`
      );
    }
    return `Translation summary · ${parts[0]}, ${parts.slice(1).join(' · ')}`;
  });

  function warningDetail(warning: TranslationWarning): string {
    if (warning.message.startsWith(warning.path)) {
      return warning.message.slice(warning.path.length).trimStart();
    }
    return warning.message;
  }

  function pinnedBy(digest: string): string {
    return artifactDocument ? pinningProviders(artifactDocument, digest).join(', ') : '';
  }

  function itemLabel(item: ConfigurationPlanItem): string {
    return item.detail ? `${item.key} · ${item.action}: ${item.detail}` : `${item.key} · ${item.action}`;
  }
</script>

<section class="promotion" aria-labelledby="promotion-title">
  <h2 id="promotion-title">{SECTIONS.configurationImportExport}</h2>

  <div class="card stack-card">
    <h3>{SECTION_COPY.configurationImportExport.exportHeading}</h3>
    <div class="page-actions">
      <Button onclick={loadExport} busy={exportAction.busy}>
        {exportAction.busy ? 'Exporting…' : 'Export configuration'}
      </Button>
      {#if exportedJSON}
        <Button onclick={downloadExport}>Download JSON</Button>
        <CopyButton value={exportedJSON} label="Copy JSON" class="button button-secondary" />
      {/if}
    </div>
    {#if exportDigest}<small class="mono muted" data-testid="export-digest">
        Digest {exportDigest}
      </small>{/if}
  </div>

  <div class="card stack-card">
    <div class="import-header">
      <h3>{SECTION_COPY.configurationImportExport.importHeading}</h3>
      <SegmentedRadioGroup
        label="Import format"
        name="import-format"
        value={importFormat}
        items={importFormatItems}
        hideLabel
        disabled={busy}
        onChange={(next) => selectFormat(next as ImportFormat)}
      />
    </div>

    <TextareaField
      label={FIELDS.configurationFile.label}
      class="mono"
      rows={8}
      error={artifactError}
      placeholder={importFormat === 'litellm'
        ? SECTION_COPY.configurationImportExport.filePlaceholderLiteLLM
        : importFormat === 'portkey'
          ? SECTION_COPY.configurationImportExport.filePlaceholderPortkey
          : FIELDS.configurationFile.placeholder}
      spellcheck="false"
      readonly={busy}
      oninput={parseArtifact}
      bind:value={artifact}
    />

    <div class="file-row">
      <div class="file-meta">
        {#if uploadedFileName}
          <span class="mono">{uploadedFileName}</span>
          <StatusBadge label="Uploaded" />
        {:else}
          <span class="muted">Upload a configuration file (.yaml, .yml, .json)</span>
        {/if}
      </div>
      <label class="file-trigger">
        <span>{uploadedFileName ? 'Replace file (.yaml, .yml, .json)' : 'Choose file'}</span>
        <input
          class="sr-only"
          type="file"
          accept=".yaml,.yml,.json,application/json,application/x-yaml,text/yaml"
          disabled={busy}
          onchange={upload}
        />
      </label>
    </div>

    {#if translation}
      <div data-testid="litellm-translation-summary">
        <Callout tone={translation.warnings.length > 0 ? 'warning' : 'info'} title={translationSummary} live="polite">
          {#if translation.warnings.length > 0}
            <ul class="translation-warnings" data-testid="litellm-warnings">
              {#each translation.warnings as warning, index (`${warning.path}:${index}`)}
                <li>
                  <code class="mono">{warning.path}</code>
                  {warningDetail(warning)}
                </li>
              {/each}
            </ul>
          {:else}
            <p>All directives mapped without warnings.</p>
          {/if}
        </Callout>
      </div>
    {/if}

    {#if translatedCredentials.length > 0}
      <div class="required-credentials" data-testid="litellm-required-credentials">
        <h4>Required credentials</h4>
        <div class="credential-list">
          {#each translatedCredentials as slot (slot.credential_ref)}
            <div class="credential-row">
              <div class="credential-meta">
                <label class="credential-label" for={`secret-${slot.credential_ref}`}>
                  <span class="mono">{slot.credential_ref}</span>
                  <span class="credential-provider muted">{slot.provider}</span>
                </label>
                {#if slot.source_env}
                  <small class="muted">From {slot.source_env}</small>
                {/if}
                {#if slot.inline_secret_stripped}
                  <small class="muted">Inline secret stripped during translation. Enter the API key here.</small>
                {/if}
              </div>
              <input
                id={`secret-${slot.credential_ref}`}
                type="password"
                autocomplete="off"
                placeholder="Enter API key"
                readonly={busy}
                bind:value={secrets[slot.credential_ref]}
                oninput={() => {
                  applyResult = '';
                }}
              />
            </div>
          {/each}
        </div>
      </div>
    {/if}

    {#if artifactDocument}
      <Advanced label="Advanced: external secret and code bindings" open={advancedBindingsOpen} defer={false}>
        <JsonField
          label="External credential bindings"
          rootType="object"
          hint="External secret references only."
          error={externalBindingsError}
          rows={4}
          placeholder={'{"provider/primary":{"store":"gcp","secret_id":"projects/project/secrets/provider","version":"1"}}'}
          template={'{\n  "provider/primary": {\n    "store": "gcp",\n    "secret_id": "projects/project/secrets/provider",\n    "version": "1"\n  }\n}'}
          readonly={busy}
          onValueChange={retireBindingPlan}
          bind:value={externalBindingsJSON}
        />
        {#if artifactDocument.code}
          <JsonField
            label="Code destination bindings"
            rootType="object"
            hint="Bind credential, owner, and API key IDs to destination IDs. Published coding routes go live on Apply."
            error={codeBindingsError}
            rows={4}
            placeholder={'{"credentials":{"account-ref":"destination-credential-id"},"users":{},"api_keys":{}}'}
            template={'{\n  "credentials": {\n    "account-ref": "destination-credential-id"\n  },\n  "users": {},\n  "api_keys": {}\n}'}
            readonly={busy}
            onValueChange={retireBindingPlan}
            bind:value={codeBindingsJSON}
          />
        {/if}
      </Advanced>
    {/if}

    {#if canPlan}
      <div class="form-actions">
        <Button
          variant={plan ? 'secondary' : 'primary'}
          onclick={runPlan}
          busy={planAction.busy || translateAction.busy}
          disabled={busy && !planAction.busy && !translateAction.busy}
        >
          Plan
        </Button>
      </div>
    {/if}
  </div>

  {#if plan}<PlanPreview
      {plan}
      {actions}
      {enrollments}
      {requiredSecrets}
      bind:secrets
      {busy}
      applying={applyMutation.busy}
      {applyResult}
      hasCode={Boolean(artifactDocument?.code)}
      {apply}
      {itemLabel}
      {pinnedBy}
    />{/if}
  <FormErrorSummary message={error} />
</section>

<style>
  .promotion {
    margin-top: 1.5rem;
  }

  .import-header {
    display: flex;
    min-width: 0;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
  }

  .import-header h3 {
    margin: 0;
  }

  .file-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
    padding: 0.625rem 0.875rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-item);
    background: var(--surface-subtle);
    font-size: var(--text-body-sm);
  }

  .file-meta {
    display: flex;
    min-width: 0;
    align-items: center;
    gap: 0.5rem;
  }

  .file-trigger {
    border-radius: var(--radius-item);
    color: var(--foreground-muted);
    font-weight: 500;
    cursor: pointer;
  }

  .file-trigger:hover {
    color: var(--foreground);
  }

  .file-trigger:has(input:focus-visible) {
    color: var(--foreground);
    outline: 2px solid var(--focus);
    outline-offset: 2px;
  }

  @supports not selector(:has(*)) {
    .file-trigger:focus-within {
      color: var(--foreground);
      outline: 2px solid var(--focus);
      outline-offset: 2px;
    }
  }

  @media (forced-colors: active) {
    .file-trigger:has(input:focus-visible),
    .file-trigger:focus-within {
      outline: 2px solid Highlight;
      outline-offset: 2px;
    }
  }

  .translation-warnings {
    display: grid;
    gap: 0.25rem;
    margin: 0.25rem 0 0;
    padding-left: 1.25rem;
    overflow-wrap: anywhere;
  }

  .required-credentials {
    display: grid;
    gap: 0.75rem;
  }

  .required-credentials h4 {
    margin: 0;
    font-size: var(--text-body-sm);
    font-weight: 600;
  }

  .credential-list {
    display: grid;
    gap: 0.75rem;
  }

  .credential-row {
    display: grid;
    grid-template-columns: minmax(12rem, 5fr) minmax(0, 7fr);
    align-items: center;
    gap: 0.5rem 1rem;
  }

  .credential-meta {
    display: grid;
    gap: 0.125rem;
    min-width: 0;
  }

  .credential-label {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: 0.375rem;
    font-size: var(--text-body-sm);
    font-weight: 500;
  }

  .credential-provider {
    font-size: var(--text-caption);
    font-weight: 400;
  }

  .credential-row input {
    width: 100%;
    min-width: 0;
  }

  @media (max-width: 40rem) {
    .credential-row {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
