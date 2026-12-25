<script lang="ts">
  import { resolve } from '$app/paths';
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { lookupRoute, routeKeys } from '#lib/domain/routes/api.js';
  import { buildPlaygroundReplayHref } from '#lib/features/playground/playgroundParams.js';
  import { UUID } from '#lib/listing/filters.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import type { RequestDetail } from './api.js';
  import RequestCodeExportDialog from './RequestCodeExportDialog.svelte';

  let { data }: { data: RequestDetail } = $props();

  const role = useRole();
  let exportOpen = $state(false);

  $effect(() => {
    void data.id;
    exportOpen = false;
  });

  const routeLookup = createQuery(() => {
    const route = data.route?.trim() ?? '';
    const canRead = UUID.test(route) ? role.allows('GET /api/v1/routes/{route_id}') : role.allows('GET /api/v1/routes');
    return {
      queryKey: routeKeys.lookup(route),
      queryFn: ({ signal }) => lookupRoute(route, signal),
      enabled: Boolean(route) && canRead
    };
  });

  const canOpenPlayground = $derived(role.allows('POST /api/v1/playground'));
  const resolvedRouteSlug = $derived(routeLookup.data?.slug?.trim() || data.route?.trim() || '');
  const playgroundHref = $derived(
    buildPlaygroundReplayHref(resolve('playground'), {
      route: resolvedRouteSlug,
      surface: data.surface,
      operation: data.operation
    })
  );
</script>

{#if canOpenPlayground}
  <a class="button button-secondary button-sm" href={playgroundHref}>
    <NavIcon name="playground" size={14} />
    Open in Playground
  </a>
{/if}

<Button small onclick={() => (exportOpen = true)}>
  <NavIcon name="code" size={14} />
  Export code
</Button>

{#if exportOpen}
  <RequestCodeExportDialog
    {data}
    routeSlug={resolvedRouteSlug}
    playgroundHref={canOpenPlayground ? playgroundHref : null}
    onClose={() => (exportOpen = false)}
  />
{/if}
