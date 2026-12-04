<script lang="ts">
  import PlanPreview from './PlanPreview.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import { captureResult, readResult } from '#lib/editing/result.js';
  import { parseNativeJSON, stringifyNativeJSON } from '#lib/nativeJson.js';
  import { ApiProblem, errorMessage } from '#lib/management/http.js';
  import { downloadBlob } from '#lib/download.js';
  import {
    applyConfiguration,
    exportConfiguration,
    grantEnrollments,
    missingSecretBindings,
    pinningProviders,
    planConfiguration,
    type ConfigurationDocument,
    type ConfigurationPlan,
    type ConfigurationPlanItem
  } from '#lib/features/settings/configuration/api.js';
  import { parseBindingInputs } from './bindings.js';

  const exportAction = useAction();
  const planAction = useAction();
  let exportDigest = $state('');
  let exportedJSON = $state('');
  let artifact = $state('');
  let artifactDocument = $state.raw<ConfigurationDocument | null>(null);
  let plan = $state<ConfigurationPlan | null>(null);
  let secrets = $state<Record<string, string>>({});
  let externalBindingsJSON = $state('');
  let codeBindingsJSON = $state('');
  let applyResult = $state<'staged' | ''>('');
  const applyMutation = useMutation();
  const busy = $derived(applyMutation.busy || planAction.busy);
  const error = $derived(
    applyMutation.error || planAction.error || exportAction.error
  );
  let artifactRevision = 0;
  const captureOwner = usePrincipalLifetime(() => {
    retireArtifact();
    artifact = '';
    exportedJSON = exportDigest = '';
    applyResult = '';
  });

  function clearErrors() {
    exportAction.dismiss();
    planAction.dismiss();
    applyMutation.dismiss();
  }

  async function loadExport() {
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

  function retireArtifact() {
    artifactRevision += 1;
    clearErrors();
    applyResult = '';
    plan = null;
    // Secret bindings answer the artifact they were entered for. OLP refuses
    // one this artifact doesn't take, such as for a slot a grant now backs.
    applyMutation.reset();
    secrets = {};
    externalBindingsJSON = '';
    codeBindingsJSON = '';
    artifactDocument = null;
  }

  function parseArtifact() {
    retireArtifact();
    const parsed = captureResult(
      () => parseNativeJSON(artifact) as ConfigurationDocument
    );
    if (parsed.ok) artifactDocument = parsed.value;
    else {
      artifactDocument = null;
      plan = null;
      planAction.check(formProblem('The artifact is not valid JSON.'));
    }
  }

  async function upload(event: Event) {
    const file = (event.currentTarget as HTMLInputElement).files?.[0];
    if (!file) return;
    const isCurrent = captureOwner();
    retireArtifact();
    artifact = '';
    const revision = artifactRevision;
    const result = await readResult(() => file.text());
    if (!isCurrent() || artifactRevision !== revision) return;
    if (!result.ok) {
      planAction.check(formProblem(errorMessage(result.error)));
      return;
    }
    artifact = result.value;
    parseArtifact();
  }

  async function runPlan() {
    if (busy || !artifactDocument) return;
    // A plan answers the document it reviewed; one that arrives after the
    // artifact changed must not enable Apply for the new document.
    const planned = artifactDocument;
    exportAction.dismiss();
    applyMutation.dismiss();
    applyResult = '';
    const checked = parseBindingInputs(
      secrets,
      externalBindingsJSON,
      codeBindingsJSON
    );
    if (!planAction.check(checked)) return;
    const succeeded = await planAction.run(
      () =>
        planConfiguration(
          planned,
          checked.value.secretBindings,
          undefined,
          checked.value.externalBindings,
          checked.value.codeBindings
        ),
      (value) => {
        if (artifactDocument !== planned) return;
        plan = value;
      },
      {
        failure: (cause) =>
          artifactDocument === planned ? errorMessage(cause) : ''
      }
    );
    if (!succeeded && artifactDocument === planned) plan = null;
  }

  async function apply() {
    if (busy || !artifactDocument) return;
    const applied = artifactDocument;
    const isCurrent = captureOwner();
    exportAction.dismiss();
    planAction.dismiss();
    applyResult = '';
    const inputs = parseBindingInputs(
      secrets,
      externalBindingsJSON,
      codeBindingsJSON
    );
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
            if (isCurrent() && artifactDocument === applied && replanned.ok)
              plan = replanned.value;
          }
          return Promise.reject(problem);
        }),
      (result, current) => {
        if (!current() || artifactDocument !== applied) return;
        plan = result;
        applyResult = 'staged';
      },
      {
        key: 'apply',
        failure: (cause) =>
          isCurrent() && artifactDocument === applied ? errorMessage(cause) : ''
      }
    );
  }

  const requiredSecrets = $derived(plan ? missingSecretBindings(plan) : []);
  const enrollments = $derived(plan ? grantEnrollments(plan) : []);
  const actions = $derived(
    plan?.actions.filter((item) => item.action !== 'enroll') ?? []
  );

  function pinnedBy(digest: string): string {
    return artifactDocument
      ? pinningProviders(artifactDocument, digest).join(', ')
      : '';
  }

  function itemLabel(item: ConfigurationPlanItem): string {
    return item.detail
      ? `${item.key} · ${item.action}: ${item.detail}`
      : `${item.key} · ${item.action}`;
  }
</script>

<section class="promotion" aria-labelledby="promotion-title">
  <h2 id="promotion-title">Configuration promotion</h2>
  <p class="section-help">
    Export a copy of the configuration without secrets, then plan and apply it
    on another installation or project. Providers and ordinary routes arrive as
    drafts. Coding routes keep their draft and latest publication, which goes
    live when you apply, so enroll destination credentials and bind them first.
  </p>

  <div class="card stack-card">
    <h3>Export</h3>
    <div class="page-actions">
      <button
        class="button button-secondary"
        type="button"
        onclick={loadExport}
        disabled={exportAction.busy}
        aria-busy={exportAction.busy}
      >
        {exportAction.busy ? 'Exporting…' : 'Export configuration'}
      </button>
      {#if exportedJSON}
        <button
          class="button button-secondary"
          type="button"
          onclick={downloadExport}
        >
          Download JSON
        </button>
        <CopyButton
          value={exportedJSON}
          label="Copy JSON"
          class="button button-secondary"
        />
      {/if}
    </div>
    {#if exportDigest}<small class="mono muted" data-testid="export-digest">
        Digest {exportDigest}
      </small>{/if}
  </div>

  <div class="card stack-card">
    <h3>Import</h3>
    <div class="form-field">
      <label for="promotion-artifact">Artifact</label>
      <textarea
        id="promotion-artifact"
        class="mono"
        rows="8"
        placeholder="Paste an exported artifact, or choose a file"
        spellcheck="false"
        bind:value={artifact}
        readonly={busy}
        oninput={parseArtifact}></textarea>
    </div>
    <input
      aria-label="Upload artifact"
      type="file"
      accept="application/json,.json"
      disabled={busy}
      onchange={upload}
    />
    {#if artifactDocument}
      <div class="form-field">
        <label for="promotion-external-bindings">
          External credential bindings
        </label>
        <textarea
          id="promotion-external-bindings"
          class="mono"
          aria-describedby="promotion-external-bindings-help"
          bind:value={externalBindingsJSON}
          oninput={() => {
            plan = null;
            applyResult = '';
          }}
          readonly={busy}
          rows="4"
          maxlength="65536"
          spellcheck="false"
          placeholder={'{"provider/primary":{"store":"gcp","secret_id":"projects/project/secrets/provider","version":"1"}}'}
        ></textarea>
        <small id="promotion-external-bindings-help">
          Optionally bind artifact references to immutable secret-store
          versions. A reference must use either an external binding or a
          plaintext binding.
        </small>
      </div>
      {#if artifactDocument.code}
        <div class="form-field">
          <label for="promotion-code-bindings">Code destination bindings</label>
          <textarea
            id="promotion-code-bindings"
            class="mono"
            aria-describedby="promotion-code-bindings-help"
            bind:value={codeBindingsJSON}
            oninput={() => {
              plan = null;
              applyResult = '';
            }}
            readonly={busy}
            rows="4"
            maxlength="65536"
            spellcheck="false"
            placeholder={'{"credentials":{"account-ref":"destination-credential-id"},"users":{},"api_keys":{}}'}
          ></textarea>
          <small id="promotion-code-bindings-help">
            Enroll destination credentials first, then bind every credential,
            personal owner and API key reference to its destination ID. Rename
            route slugs when copying into another project on this installation.
          </small>
        </div>
      {/if}
      <div class="form-actions">
        <button
          class={['button', plan ? 'button-secondary' : 'button-primary']}
          type="button"
          onclick={runPlan}
          disabled={busy}
          aria-busy={planAction.busy}
        >
          Plan
        </button>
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
  {#if error}<p class="inline-problem" role="alert">{error}</p>{/if}
</section>

<style>
  .promotion {
    margin-top: 1.5rem;
  }

  .promotion > .section-help {
    margin-top: var(--space-tight);
  }
</style>
