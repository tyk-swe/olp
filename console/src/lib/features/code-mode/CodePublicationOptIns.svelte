<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';

  let {
    translation = $bindable(),
    codexCLIIdentity = $bindable(),
    hasCodex
  }: { translation: boolean; codexCLIIdentity: boolean; hasCodex: boolean } = $props();
</script>

<div class="form-field">
  <CheckField id="code-translation" label="Translate between client protocols" bind:checked={translation} />
  <small>
    Lets Claude Code, Codex CLI and OpenCode use models whose subscription speaks another protocol. Requests and replies
    are translated over HTTP. Codex CLI falls back from WebSockets to HTTP for those models.
  </small>
</div>

{#if hasCodex || codexCLIIdentity}
  <div class="form-field">
    <CheckField
      id="code-codex-cli-identity"
      label="Enable Codex CLI identity compatibility"
      bind:checked={codexCLIIdentity}
    />
    <small>
      Normalizes Codex CLI identity headers and request structure on native Codex HTTP and WebSocket traffic.
    </small>
    {#if codexCLIIdentity}
      <Callout tone="warning">
        Using subscription accounts with Codex CLI identity compatibility may violate provider terms and risk account
        suspension. Review before publishing.
      </Callout>
    {/if}
  </div>
{/if}
