<script lang="ts">
  import { page } from '$app/state';
  import { requestList } from '#lib/features/usage/history/requestListState.js';

  let { children } = $props();
  requestList.init(() => (page.params.requestId ? `/${page.params.requestId}` : ''));
</script>

{@render children()}
