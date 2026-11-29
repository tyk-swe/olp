<script lang="ts">
  import type { Snippet } from 'svelte';
  import type { Project } from '#lib/domain/projects/api.js';
  import PublicationPromptFields from './PublicationPromptFields.svelte';
  import PublicationTools from './PublicationTools.svelte';
  import PublicationTrustFields from './PublicationTrustFields.svelte';
  import type {
    PublicationAction,
    PublicationForm,
    ServerPricingForm
  } from './form.js';
  import { listServers } from './api.js';
  import type { MCPServer, Publication, Revision } from './api.js';
  import type { PublicationKind } from '#lib/domain/publications/api.js';

  let {
    kind,
    current,
    busy,
    canPrice,
    canManage,
    canTrust,
    unsaved,
    revisionID,
    inspected,
    pricingNotice,
    status,
    projects,
    servers,
    form = $bindable(),
    server = $bindable(),
    serverID = $bindable(),
    pricing = $bindable(),
    credential = $bindable(),
    removeCredential = $bindable(),
    entraClientSecret = $bindable(),
    confirmRetire = $bindable(),
    onWrite,
    onAbandon,
    onChooseServer,
    onSavePricing,
    onAddTool,
    onInspect
  }: {
    kind: PublicationKind;
    current: Publication | null;
    busy: boolean;
    canPrice: boolean;
    canManage: boolean;
    canTrust: boolean | undefined;
    unsaved: boolean;
    revisionID: string;
    inspected: Revision | null;
    pricingNotice: string;
    status: Snippet;
    projects: Project[];
    servers: Awaited<ReturnType<typeof listServers>>;
    form: PublicationForm;
    server: MCPServer | null;
    serverID: string;
    pricing: ServerPricingForm | null;
    credential: string;
    removeCredential: boolean;
    entraClientSecret: string;
    confirmRetire: boolean;
    onWrite: (action: PublicationAction) => void;
    onAbandon: () => void;
    onChooseServer: () => void;
    onSavePricing: () => void;
    onAddTool: (name: string) => void;
    onInspect: () => void;
  } = $props();

  const formID = $props.id();
</script>

<section class="card stack-card" aria-label="Publication editor">
  <h2>{current ? 'Review publication' : 'New draft'}</h2>
  <form
    id={formID}
    onsubmit={(event) => {
      event.preventDefault();
      void onWrite('save');
    }}
  >
    <fieldset disabled={busy || !canManage}>
      <label class="form-field">
        Name <input bind:value={form.name} maxlength="100" required />
      </label>
      <label class="form-field">
        Project <select
          aria-label="Project"
          bind:value={form.project}
          disabled={!!current}
          onchange={() => {
            server = null;
            pricing = null;
            serverID = '';
            form.tools = [];
          }}
          required
        >
          <option value="">Choose a project</option>
          {#each projects as project (project.id)}
            <option value={project.id}>{project.name}</option>
          {/each}
        </select>
      </label>

      {#if kind === 'toolsets'}
        <PublicationTools
          bind:form
          bind:server
          bind:serverID
          bind:pricing
          {servers}
          {busy}
          {canPrice}
          {pricingNotice}
          {onChooseServer}
          {onSavePricing}
          {onAddTool}
        />
      {:else if kind === 'prompts'}
        <PublicationPromptFields bind:form />
      {:else}
        <PublicationTrustFields
          bind:form
          {canTrust}
          bind:credential
          bind:removeCredential
          bind:entraClientSecret
        />
      {/if}
    </fieldset>
  </form>
  {#if current}
    <div class="group">
      <h3>Publish</h3>
      <p class="section-help">
        Current revision: <code>{current.revision_id ?? 'Not published'}</code>
      </p>
      <div class="page-actions">
        <button
          class="button button-secondary"
          type="button"
          disabled={busy ||
            !canManage ||
            unsaved ||
            !!credential ||
            !!entraClientSecret ||
            removeCredential}
          onclick={() => onWrite('publish')}
        >
          Publish saved draft
        </button>
      </div>
      {#if unsaved}<p class="inline-status">
          Save edits before publishing.
        </p>{/if}
    </div>
    <div class="group">
      <h3>Revisions</h3>
      <label class="form-field">
        Revision UUID <input bind:value={revisionID} disabled={busy} />
      </label>
      <div class="page-actions">
        <button
          class="button button-secondary"
          type="button"
          disabled={busy || !revisionID}
          onclick={onInspect}
        >
          Inspect immutable revision
        </button>
        {#if kind === 'prompts'}
          <button
            class="button button-secondary"
            type="button"
            disabled={busy || !canManage || !revisionID || unsaved}
            onclick={() => onWrite('staging')}
          >
            Set staging
          </button>
          <button
            class="button button-secondary"
            type="button"
            disabled={busy || !canManage || !revisionID || unsaved}
            onclick={() => onWrite('production')}
          >
            Set production
          </button>
        {/if}
      </div>
      {#if inspected}
        <p class="section-help">
          Digest: <code>{inspected.digest}</code>, labels: {inspected.labels.join(
            ', '
          ) || 'none'}
        </p>
        <pre class="code-block">{JSON.stringify(
            inspected.definition,
            null,
            2
          )}</pre>
      {/if}
    </div>
    <div class="group">
      <h3>Retire</h3>
      <label class="check-field">
        <input
          type="checkbox"
          bind:checked={confirmRetire}
          disabled={busy || !canManage}
        /> Retire and revoke this publication
      </label>
      <div class="page-actions">
        <button
          class="button button-danger"
          type="button"
          disabled={busy || !canManage || !confirmRetire}
          onclick={() => onWrite('retire')}
        >
          Confirm retirement
        </button>
      </div>
    </div>
  {/if}
  <div class="form-actions is-sticky">
    {@render status()}
    <button
      class="button button-primary"
      type="submit"
      form={formID}
      disabled={busy || !canManage}
    >
      Save draft
    </button>
    <button
      class="button button-quiet"
      type="button"
      disabled={busy}
      onclick={onAbandon}
    >
      Close
    </button>
  </div>
</section>

<style>
  form,
  fieldset,
  .group {
    display: grid;
    gap: 1rem;
    min-width: 0;
    margin: 0;
    padding: 0;
  }
</style>
