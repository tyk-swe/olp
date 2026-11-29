<script lang="ts">
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { useQueryClient } from '@tanstack/svelte-query';
  import { brandingKey } from '#lib/shell/branding/api.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import SetupPage from '#lib/features/identity/setup/SetupPage.svelte';

  const queryClient = useQueryClient();

  function finishSetup() {
    void queryClient.invalidateQueries({ queryKey: brandingKey });
    void goto(resolve(''), { replace: true });
  }
</script>

<PageTitle title="Set up" />

<svelte:head>
  <meta
    name="description"
    content="Create the owner account for this OpenLLMProxy installation."
  />
</svelte:head>

<SetupPage onDone={finishSetup} />
