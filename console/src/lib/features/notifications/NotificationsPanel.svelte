<script lang="ts">
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { holds } from '#lib/session/authorization.js';
  import AlertFindings from './AlertFindings.svelte';
  import NotificationDestinations from './NotificationDestinations.svelte';
  import NotificationRules from './NotificationRules.svelte';
  import NotificationDeliveries from './NotificationDeliveries.svelte';

  let { view }: { view: 'alerts' | 'destinations' | 'rules' | 'deliveries' } = $props();

  const access = useRole();
  const canManage = $derived(
    access.allows(
      view === 'destinations' ? 'POST /api/v1/notifications/destinations' : 'POST /api/v1/notifications/rules'
    )
  );
  const canTriage = $derived(access.allows('PATCH /api/v1/notifications/alerts/{alert_finding_id}'));
  const installationWide = $derived(holds(access.user, 'settings'));
</script>

{#if view === 'alerts'}
  <AlertFindings {canTriage} {installationWide} />
{:else if view === 'destinations'}
  <NotificationDestinations
    {canManage}
    {installationWide}
    canDelete={access.allows('DELETE /api/v1/notifications/destinations/{notification_destination_id}')}
  />
{:else if view === 'rules'}
  <NotificationRules
    {canManage}
    {installationWide}
    canDelete={access.allows('DELETE /api/v1/notifications/rules/{notification_rule_id}')}
  />
{:else}
  <NotificationDeliveries />
{/if}
