<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import RoutingPolicyEditor from '#lib/features/routes/routing/RoutingPolicyEditor.svelte';

  const INSTALLATION_ID = '00000000-0000-0000-0000-000000000000';
  const access = useRole();
</script>

<PageTitle title="Default routing" />

<p class="lede">Applies to every route unless an organization, project or route sets its own.</p>
<RoutingPolicyEditor
  scope="installation"
  id={INSTALLATION_ID}
  canManage={access.allows('PUT /api/v1/settings/{key}')}
/>
