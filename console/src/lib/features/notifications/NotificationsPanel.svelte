<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { holds } from '#lib/session/authorization.js';
  import NotificationDestinations from './NotificationDestinations.svelte';
  import NotificationRules from './NotificationRules.svelte';
  import NotificationDeliveries from './NotificationDeliveries.svelte';

  let { view }: { view: 'destinations' | 'rules' | 'deliveries' } = $props();

  const access = useRole();
  const canManage = $derived(
    access.allows(
      view === 'destinations'
        ? 'POST /api/v1/notifications/destinations'
        : 'POST /api/v1/notifications/rules'
    )
  );
  const installationWide = $derived(holds(access.user, 'settings'));
</script>

<PageTitle title="Notifications" />

{#if view === 'destinations'}
  <NotificationDestinations
    {canManage}
    {installationWide}
    canDelete={access.allows(
      'DELETE /api/v1/notifications/destinations/{notification_destination_id}'
    )}
  />
{:else if view === 'rules'}
  <NotificationRules
    {canManage}
    {installationWide}
    canDelete={access.allows(
      'DELETE /api/v1/notifications/rules/{notification_rule_id}'
    )}
  />
{:else}
  <NotificationDeliveries />
{/if}
