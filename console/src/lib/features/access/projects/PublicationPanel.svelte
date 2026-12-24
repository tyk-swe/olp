<script lang="ts">
  import FormActions from '#lib/components/FormActions.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import Button from '#lib/components/Button.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
  import Callout from '#lib/components/Callout.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { errorMessage } from '#lib/management/http.js';
  import { getPublication, putPublication } from './api';
  import { projectKeys } from '#lib/domain/projects/api.js';
  let { projectId }: { projectId: string } = $props();
  const access = useRole();
  const client = useQueryClient();
  const publication = createQuery(() => ({
    queryKey: projectKeys.publication(projectId),
    queryFn: ({ signal }) => getPublication(projectId, signal)
  }));
  let enabled = $state(false);
  let pricesPublic = $state(false);
  let etag = $state('');
  let saved = $state<{ enabled: boolean; pricesPublic: boolean } | null>(null);
  const action = useAction();
  const allowed = $derived(access.allows('PUT /api/v1/projects/{project_id}/catalog'));
  const dirty = $derived(
    Boolean(etag && saved) && allowed && (enabled !== saved!.enabled || pricesPublic !== saved!.pricesPublic)
  );
  guardUnsavedChanges(() => dirty, { includeSearch: true });
  $effect(() => {
    if (publication.data && !etag) {
      enabled = publication.data.enabled;
      pricesPublic = publication.data.prices_public;
      etag = publication.data.etag;
      saved = { enabled: publication.data.enabled, pricesPublic: publication.data.prices_public };
    }
  });
  async function reload() {
    const result = await publication.refetch();
    if (!result.isSuccess) return;
    enabled = result.data.enabled;
    pricesPublic = result.data.prices_public;
    etag = result.data.etag;
    saved = { enabled: result.data.enabled, pricesPublic: result.data.prices_public };
    action.reset();
  }
  async function save(event: SubmitEvent) {
    event.preventDefault();
    await action.run(
      () => putPublication(projectId, { enabled, prices_public: pricesPublic, etag }),
      async (result) => {
        client.setQueryData(projectKeys.publication(projectId), result);
        enabled = result.enabled;
        pricesPublic = result.prices_public;
        etag = result.etag;
        saved = { enabled: result.enabled, pricesPublic: result.prices_public };
        notify('Catalog publication saved.');
      }
    );
  }
</script>

<section class="card stack-card" aria-label="Public model catalog">
  <h2>Public model catalog</h2>
  {#if publication.isError}<Callout tone="danger">
      {errorMessage(publication.error)}
    </Callout>{/if}
  <FormErrorSummary message={action.error} />
  {#if publication.isPending}
    <Skeleton label="Loading catalog publication…" rows={2} />
  {:else}
    <form class="stack" onsubmit={save}>
      <fieldset class="stack" disabled={action.busy || !etag || !allowed}>
        <CheckField bind:checked={enabled} label="Publish project catalog" />
        <CheckField bind:checked={pricesPublic} label="Include current declared prices in the public catalog" />
      </fieldset>
      <FormActions submit="Save publication" busy={action.busy} disabled={!etag || !allowed}>
        <Button variant="quiet" disabled={action.busy} busy={publication.isFetching} onclick={reload}>
          Reload publication
        </Button>
      </FormActions>
    </form>
  {/if}
  {#if publication.data?.enabled}<p>
      <a href={`/catalog/public/${projectId}`} target="_blank" rel="noreferrer"> Open public model catalog </a>
    </p>{/if}
</section>
