<script lang="ts">
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { pluginQueries, activeBuilds, pluginKeys } from '#lib/domain/plugins/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { formatDate } from '#lib/format.js';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { validatePermissions, serverFields, type NetworkField } from '../../plugins/builds/permissions.js';
  import { codeKeys } from '../api.js';
  import { command, updatePermissions, type Runner } from './api.js';
  let { runner, events }: { runner: Runner; events: Runner['blocked_origins'] } = $props();
  const access = useRole();
  const client = useQueryClient();
  const canAllow = $derived(
    access.allows('PATCH /api/v1/code/plugin-builds/{id}/permissions') &&
      runner.owner_id === access.user?.id &&
      runner.egress_mode === 'allowlist'
  );
  const builds = createQuery(() => ({
    ...pluginQueries.builds(),
    enabled: canAllow && !!events.length,
    select: activeBuilds
  }));
  const build = $derived(builds.data?.find((item) => item.id === runner.build_id));
  const action = useMutation<NetworkField>(() => builds.refetch());
  const retry = useMutation();
  const recent = $derived(
    events.filter((item, index) => events.findIndex((other) => other.origin === item.origin) === index)
  );
  async function allow(origin: string) {
    const current = build;
    if (!canAllow || current?.egress_mode !== 'allowlist') return;
    const checked = validatePermissions(current.egress_mode, [...current.allowed_origins, origin]);
    if (!action.check(checked)) return;
    await action.submit(
      { ...checked.value, etag: current.etag },
      ({ allowed_origins, egress_mode }, key) => updatePermissions(current, { allowed_origins, egress_mode }, key),
      async () => {
        await client.invalidateQueries({ queryKey: pluginKeys.builds });
        if (runner.online)
          await retry.submit({ kind: 'refresh' } as const, (body, key) => command(runner.id, body, key));
        await client.invalidateQueries({ queryKey: codeKeys.root });
      },
      { serverFields, key: origin }
    );
  }
</script>

{#if recent.length}
  <Callout tone="warning" title="Recently blocked origins">
    {#each recent as item (item.origin)}
      <div class="page-actions">
        <code>{item.method} {item.origin}</code> <small>{formatDate(item.occurred_at)}</small>
        {#if canAllow && build?.egress_mode === 'allowlist' && !build.allowed_origins.includes(item.origin)}
          <Button
            small
            disabled={action.busy}
            busy={action.key === item.origin}
            srContext={item.origin}
            onclick={() => allow(item.origin)}
          >
            Allow origin & retry
          </Button>
        {/if}
      </div>
    {/each}
    {#if canAllow}<p>
        Allowing an origin updates all accounts on this build and retries discovery on this connected runner.
      </p>{/if}
    {#if canAllow && builds.isError}<Button onclick={() => builds.refetch()}>Retry loading permissions</Button>{/if}
    <FormErrorSummary message={action.error || action.fieldErrors.origins || action.fieldErrors.mode || retry.error} />
  </Callout>
{/if}
