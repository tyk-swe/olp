<script lang="ts">
  import Dialog from '#lib/components/Dialog.svelte';
  import type { CodeRoute } from '#lib/features/code-mode/api.js';
  import ClientConfiguration from './ClientConfiguration.svelte';

  let {
    route,
    gatewayURL,
    onGatewayURLChange,
    onClose
  }: {
    route: CodeRoute;
    gatewayURL: string;
    onGatewayURLChange: (value: string) => void;
    onClose: () => void;
  } = $props();
</script>

<Dialog
  title={`Connect to /code/${route.slug}`}
  description={`Revision ${route.revision} · Copy configuration into your coding assistant.`}
  placement="side"
  size="wide"
  {onClose}
>
  <ClientConfiguration {route} {gatewayURL} {onGatewayURLChange} />
</Dialog>
