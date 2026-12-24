<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { stateTitle } from '#lib/format.js';
  import QueryView from '#lib/components/QueryView.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { guardUnsavedChanges, hasChanges } from '#lib/editing/unsavedChanges.js';
  import { FIXED_ROLES } from '#lib/management/enums.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { getSAML, saveSAML, importSAML } from './api';
  import {
    formatSamlRoleMappingLines,
    SAML_EMAIL_MAPPINGS_TEMPLATE,
    SAML_GROUP_MAPPINGS_TEMPLATE,
    samlDraft,
    samlImportServerFields,
    samlServerFields,
    syncSamlMappingsFromLines,
    validateSaml,
    type SamlField
  } from './samlDraft';
  import { samlKeys } from './api';
  const access = useRole();
  const roles = FIXED_ROLES.toReversed();
  const client = useQueryClient();
  const query = createQuery(() => ({ queryKey: samlKeys.configuration(), queryFn: ({ signal }) => getSAML(signal) }));
  const editable = $derived(access.allows('PUT /api/v1/saml/configuration'));
  let draft = $state(samlDraft()),
    saved = $state.raw<ReturnType<typeof samlDraft> | null>(null),
    url = $state(''),
    etag = $state(''),
    loaded = $state(false),
    form = $state<HTMLFormElement>(),
    emailLines = $state(''),
    groupLines = $state(''),
    emailLineError = $state<string | undefined>(),
    groupLineError = $state<string | undefined>();
  const dirty = $derived(
    loaded && saved !== null && (hasChanges(saved, $state.snapshot(draft)) || Boolean(emailLineError || groupLineError))
  );
  guardUnsavedChanges(() => dirty);
  const saml = useAction<SamlField>();
  const fallback = 'SAML configuration could not be changed.';

  function syncLinesFromDraft() {
    const emailFormatted = formatSamlRoleMappingLines(draft.emailMappings);
    if (emailFormatted !== null) {
      emailLines = emailFormatted;
      emailLineError = undefined;
    }
    const groupFormatted = formatSamlRoleMappingLines(draft.groupMappings);
    if (groupFormatted !== null) {
      groupLines = groupFormatted;
      groupLineError = undefined;
    }
  }

  function onEmailLinesInput(text: string) {
    emailLines = text;
    const synced = syncSamlMappingsFromLines(text, draft.emailMappings);
    if (synced.ok) {
      emailLineError = undefined;
      draft.emailMappings = synced.json;
    } else {
      emailLineError = synced.error;
    }
  }

  function onGroupLinesInput(text: string) {
    groupLines = text;
    const synced = syncSamlMappingsFromLines(text, draft.groupMappings);
    if (synced.ok) {
      groupLineError = undefined;
      draft.groupMappings = synced.json;
    } else {
      groupLineError = synced.error;
    }
  }

  function load() {
    const existing = query.data;
    if (existing) {
      draft = samlDraft(existing);
      etag = existing.etag;
    } else draft.rotate = false;
    saved = $state.snapshot(draft);
    syncLinesFromDraft();
    loaded = true;
  }
  $effect(() => {
    if (query.isSuccess && !loaded) load();
  });
  async function focusProblem() {
    if (form) await focusFormError(form);
  }
  async function save(event: SubmitEvent) {
    event.preventDefault();
    if (emailLineError || groupLineError) {
      saml.check({ ok: false, fieldErrors: { emailMappings: emailLineError, groupMappings: groupLineError } });
      return focusProblem();
    }
    const checked = validateSaml(draft);
    if (!saml.check(checked)) return focusProblem();
    const saved = await saml.run(
      () => saveSAML(checked.value, etag || undefined),
      (data) => {
        client.setQueryData(samlKeys.configuration(), data);
        load();
        notify('SAML configuration saved. Pending sign-ins were invalidated.');
      },
      { key: 'save', fallback, serverFields: samlServerFields }
    );
    if (!saved) await focusProblem();
  }
  async function importMetadata() {
    const trimmedUrl = url.trim();
    const imported = await saml.run(
      () => importSAML(trimmedUrl),
      (data) => {
        draft.metadata = data.metadata_xml;
        notify('Metadata imported. Save to publish trust.');
      },
      { key: 'import', fallback, serverFields: samlImportServerFields }
    );
    if (!imported) await focusProblem();
  }
  function reload() {
    void saml.run(
      () => query.refetch(),
      () => load(),
      { key: 'reload', fallback }
    );
  }
</script>

<section class="card stack-card" aria-label="SAML configuration">
  <h2>SAML</h2>
  <QueryView
    {query}
    loading="Loading SAML configuration…"
    failure={errorMessage(query.error, 'SAML configuration is unavailable.')}
  >
    <form novalidate class="stack" bind:this={form} onsubmit={save}>
      <FormErrorSummary message={saml.error} flush />
      <fieldset class="stack" disabled={saml.busy || !editable}>
        <legend>Identity provider</legend><CheckField bind:checked={draft.enabled} label="Enable SAML sign-in" />
        <FormField label="Metadata URL" error={saml.fieldErrors.url}>
          {#snippet control(attributes)}
            <input {...attributes} type="url" bind:value={url} />
            <small>Review the imported XML before saving.</small>
          {/snippet}
        </FormField>
        <Button busy={saml.key === 'import'} disabled={!url.trim() || saml.busy} onclick={importMetadata}>
          Import metadata
        </Button>
        <TextareaField
          label="Identity provider metadata XML"
          error={saml.fieldErrors.metadata}
          class="mono"
          bind:value={draft.metadata}
          rows={8}
          required
          maxlength={1048576}
        />
        <div class="attributes">
          <InputField
            label="Email attribute"
            error={saml.fieldErrors.email}
            bind:value={draft.email}
            required
            maxlength={256}
          />
          <InputField
            label="Groups attribute"
            error={saml.fieldErrors.groups}
            bind:value={draft.groups}
            maxlength={256}
          />
          <InputField
            label="Display name attribute"
            error={saml.fieldErrors.display}
            bind:value={draft.display}
            maxlength={256}
          />
        </div>
        <SelectField
          label="Default role"
          error={saml.fieldErrors.defaultRole}
          bind:value={draft.defaultRole}
          placeholder="Deny unless explicitly mapped"
          options={roles.map((value) => ({ value, label: stateTitle(value) }))}
        />
        <p class="section-help">One <code>claim-value=role</code> per line. Email mappings take precedence.</p>
        <TextareaField
          label="Email mappings"
          error={emailLineError}
          class="mono"
          rows={4}
          placeholder="owner@example.com=owner"
          value={emailLines}
          oninput={(event) => onEmailLinesInput(event.currentTarget.value)}
        />
        <TextareaField
          label="Group mappings"
          error={groupLineError}
          class="mono"
          rows={4}
          placeholder="platform-team=operator"
          value={groupLines}
          oninput={(event) => onGroupLinesInput(event.currentTarget.value)}
        />
        <Advanced label="Edit as JSON" defer={false}>
          <JsonField
            label="Email role mappings (JSON)"
            rootType="array"
            error={saml.fieldErrors.emailMappings}
            template={SAML_EMAIL_MAPPINGS_TEMPLATE}
            rows={4}
            bind:value={draft.emailMappings}
            onValueChange={(next) => {
              const formatted = formatSamlRoleMappingLines(next);
              if (formatted !== null) {
                emailLines = formatted;
                emailLineError = undefined;
              }
            }}
          />
          <JsonField
            label="Group role mappings (JSON)"
            rootType="array"
            hint="Use an array of objects with claim_value and role."
            error={saml.fieldErrors.groupMappings}
            template={SAML_GROUP_MAPPINGS_TEMPLATE}
            rows={4}
            bind:value={draft.groupMappings}
            onValueChange={(next) => {
              const formatted = formatSamlRoleMappingLines(next);
              if (formatted !== null) {
                groupLines = formatted;
                groupLineError = undefined;
              }
            }}
          />
        </Advanced>
        {#if query.data}<CheckField bind:checked={draft.rotate} label="Replace service-provider signing key" />
          <p class="section-help">Update your IdP with the new certificate. Pending sign-ins will fail.</p>{/if}
      </fieldset>
      <FormActions
        sticky
        submit={editable ? 'Save SAML configuration' : undefined}
        busy={saml.key === 'save'}
        disabled={saml.busy}
      >
        <Button busy={saml.key === 'reload'} disabled={saml.busy} onclick={reload}>Reload saved configuration</Button>
      </FormActions>
    </form>
    {#if query.data}<h3>Service provider</h3>
      <dl class="detail-list">
        <dt>Entity ID</dt>
        <dd>{query.data.service_provider_id}</dd>
        <dt>Assertion consumer</dt>
        <dd>
          {new URL('/api/v1/saml/acs', query.data.service_provider_id).href}
        </dd>
      </dl>
      <a class="button button-secondary" href="/api/v1/saml/metadata" target="_blank" rel="noreferrer">
        Open service-provider metadata
      </a>
      <TextareaField
        label="Public signing certificate"
        class="mono"
        readonly
        value={query.data.signing_certificate}
        rows={5}
      />{/if}
  </QueryView>
</section>

<style>
  fieldset > :global(.button) {
    justify-self: start;
  }

  .attributes {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(12rem, 1fr));
    gap: var(--space);
  }

  .detail-list {
    margin: 0;
  }
</style>
