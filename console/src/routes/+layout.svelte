<script lang="ts">
  import { onNavigate } from '$app/navigation';
  import { QueryClient, QueryClientProvider } from '@tanstack/svelte-query';
  import { onDestroy, onMount } from 'svelte';
  import { authLifecycle } from '#lib/session/lifecycle.js';
  import { retryQuery } from '#lib/management/http.js';
  import '../app.css';
  import Toaster from '#lib/components/Toaster.svelte';
  import UnsavedChangesHost from '#lib/editing/UnsavedChangesHost.svelte';
  import MFAConfirmationHost from '#lib/features/identity/mfa/MFAConfirmationHost.svelte';
  import { pageTransition } from '#lib/shell/pageTransition.js';

  let { children } = $props();
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: {
        retry: retryQuery,
        refetchOnWindowFocus: false,
        retryDelay: 1_000,
        staleTime: 30_000,
        queryKeyHashFn: (queryKey) => authLifecycle.queryKeyHash(queryKey)
      }
    }
  });
  const detachQueryClient = authLifecycle.attachQueryClient(queryClient);

  onNavigate((navigation) =>
    pageTransition(navigation, {
      startViewTransition: document.startViewTransition?.bind(document),
      reducedMotion: () => matchMedia('(prefers-reduced-motion: reduce)').matches
    })
  );

  onMount(() => authLifecycle.connectTabs());

  onDestroy(() => {
    authLifecycle.abortAuthenticationWork();
    detachQueryClient();
    queryClient.clear();
  });
</script>

<QueryClientProvider client={queryClient}>
  {@render children()}
  <MFAConfirmationHost />
  <UnsavedChangesHost />
  <Toaster />
</QueryClientProvider>
