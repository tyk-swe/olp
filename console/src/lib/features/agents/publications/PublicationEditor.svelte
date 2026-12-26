<script lang="ts">
  import { resolve } from '$app/paths';
  import type { Snippet } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';

  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import InputField from '#lib/components/InputField.svelte';
  import { staticOptions } from '#lib/components/entityOptions.js';
  import PublicationPromptFields from './PublicationPromptFields.svelte';
  import PublicationTools from './PublicationTools.svelte';
  import PublicationTrustFields from './PublicationTrustFields.svelte';
  import type { PublicationAction, PublicationEditorDraft } from './form.js';
  import type { Publication, Revision } from './publicationApi.js';
  import { listServers } from '#lib/features/agents/servers/serverApi.js';
  import type { PublicationKind } from '#lib/domain/publications/api.js';
  import { buildPlaygroundReplayHref } from '#lib/features/playground/playgroundParams.js';

  let {
    kind,
    current,
    busy,
    busyKey = '',
    canPrice,
    canManage,
    canTrust,
    unsaved,
    inspected,
    status,
    projects,
    servers,
    draft = $bindable(),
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
    busyKey?: string;
    canPrice: boolean;
    canManage: boolean;
    canTrust: boolean | undefined;
    unsaved: boolean;
    inspected: Revision | null;
    status: Snippet;
    projects: readonly { id: string; name: string }[];
    servers: Awaited<ReturnType<typeof listServers>>;
    draft: PublicationEditorDraft;
    onWrite: (action: PublicationAction) => void;
    onAbandon: () => void;
    onChooseServer: () => void;
    onSavePricing: () => void;
    onAddTool: (name: string) => void;
    onInspect: () => void;
  } = $props();

  const formID = $props.id();

  const projectSource = staticOptions(() => projects.map((project) => ({ value: project.id, label: project.name })));
  const revisionSource = staticOptions(() =>
    current?.revision_id
      ? [{ value: current.revision_id, label: 'Current published revision', detail: current.revision_id.slice(0, 8) }]
      : []
  );
  const playgroundHref = $derived(
    kind === 'prompts' && current
      ? buildPlaygroundReplayHref(resolve('playground'), {
          prompt: current.id,
          revision: draft.revisionID || undefined
        })
      : ''
  );

  function changeProject() {
    draft = { ...draft, server: null, serverID: '', pricing: null, form: { ...draft.form, tools: [] } };
  }

  async function retirePublication() {
    if (!current || busy || !canManage) return;
    const confirmed = await confirmAction({
      title: `Retire ${current.name}?`,
      body: 'Retiring revokes this publication and prevents further use.',
      confirmLabel: 'Retire publication',
      danger: true
    });
    if (!confirmed) return;
    onWrite('retire');
  }
</script>

<section class="card stack-card" aria-label="Publication editor">
  <h2>{current ? 'Review publication' : 'New draft'}</h2>
  <form
    novalidate
    class="stack"
    id={formID}
    onsubmit={(event) => {
      event.preventDefault();
      void onWrite('save');
    }}
  >
    <fieldset class="stack" disabled={busy || !canManage}>
      <FormRequiredLegend />
      <InputField label="Name" required bind:value={draft.form.name} />
      <FormField label="Project" required>
        {#snippet control(attributes)}
          <EntityPicker
            {...attributes}
            source={projectSource}
            emptyLabel="Choose a project"
            disabled={!!current}
            bind:value={draft.form.project}
            onchange={changeProject}
          />
        {/snippet}
      </FormField>

      {#if kind === 'toolsets'}
        <PublicationTools
          bind:form={draft.form}
          bind:server={draft.server}
          bind:serverID={draft.serverID}
          bind:pricing={draft.pricing}
          {servers}
          {busy}
          {busyKey}
          {canPrice}
          {onChooseServer}
          {onSavePricing}
          {onAddTool}
        />
      {:else if kind === 'prompts'}
        <PublicationPromptFields bind:form={draft.form} />
      {:else}
        <PublicationTrustFields
          bind:form={draft.form}
          {canTrust}
          showRequiredLegend={false}
          bind:credential={draft.credential}
          bind:removeCredential={draft.removeCredential}
          bind:entraClientSecret={draft.entraClientSecret}
        />
      {/if}
    </fieldset>
  </form>
  {#if current}
    <div class="stack">
      <h3>Publish</h3>
      <p class="section-help">
        Current revision: <code>{current.revision_id ?? 'Not published'}</code>
      </p>
      <div class="page-actions">
        <Button
          disabled={busy ||
            !canManage ||
            unsaved ||
            !!draft.credential ||
            !!draft.entraClientSecret ||
            draft.removeCredential}
          busy={busyKey === 'publish'}
          onclick={() => onWrite('publish')}
        >
          Publish saved draft
        </Button>
      </div>
      {#if unsaved}<p class="inline-status">Save edits before publishing.</p>{/if}
    </div>
    <div class="stack">
      <h3>Revisions</h3>
      <FormField label="Revision">
        {#snippet control(attributes)}
          <EntityPicker
            {...attributes}
            source={revisionSource}
            emptyLabel="Choose a revision"
            disabled={busy}
            bind:value={draft.revisionID}
          />
        {/snippet}
      </FormField>
      <div class="page-actions">
        <Button disabled={busy || !draft.revisionID} busy={busyKey === 'inspect'} onclick={onInspect}>
          Inspect immutable revision
        </Button>
        {#if kind === 'prompts'}
          <Button
            disabled={busy || !canManage || !draft.revisionID || unsaved}
            busy={busyKey === 'staging'}
            onclick={() => onWrite('staging')}
          >
            Set staging
          </Button>
          <Button
            disabled={busy || !canManage || !draft.revisionID || unsaved}
            busy={busyKey === 'production'}
            onclick={() => onWrite('production')}
          >
            Set production
          </Button>
        {/if}
      </div>
      {#if inspected}
        <p class="section-help">
          Digest: <code>{inspected.digest}</code>, labels: {inspected.labels.join(', ') || 'none'}
        </p>
        <CodeBlock label="Inspected revision definition">{JSON.stringify(inspected.definition, null, 2)}</CodeBlock>
      {/if}
    </div>
    <div class="stack">
      <h3>Retire</h3>
      <div class="page-actions">
        <Button variant="danger" disabled={busy || !canManage} busy={busyKey === 'retire'} onclick={retirePublication}>
          Retire publication
        </Button>
      </div>
    </div>
  {/if}
  {@render status()}
  <div class="form-actions is-sticky">
    <Button variant="primary" type="submit" form={formID} disabled={busy || !canManage} busy={busyKey === 'save'}>
      Save draft
    </Button>
    {#if playgroundHref}
      <!-- eslint-disable-next-line svelte/no-navigation-without-resolve -->
      <a class="button" href={playgroundHref}>
        <NavIcon name="playground" size={15} />
        Open in Playground
      </a>
    {/if}
    <Button variant="quiet" disabled={busy} onclick={onAbandon}>Close</Button>
  </div>
</section>
