<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';

  let {
    chatToCodex = $bindable(),
    messagesToCodex = $bindable(),
    chatToAntigravity = $bindable(),
    codexCLIIdentity = $bindable(),
    hasCodex = true,
    hasAntigravity = true
  }: {
    chatToCodex: boolean;
    messagesToCodex: boolean;
    chatToAntigravity: boolean;
    codexCLIIdentity: boolean;
    hasCodex?: boolean;
    hasAntigravity?: boolean;
  } = $props();

  const showCodex = $derived(hasCodex || chatToCodex || messagesToCodex || codexCLIIdentity);
  const showAntigravity = $derived(hasAntigravity || chatToAntigravity);
</script>

{#if showCodex}
  <div class="form-field">
    <CheckField
      id="code-chat-to-codex"
      label="Translate Chat through Codex (for OpenCode)"
      bind:checked={chatToCodex}
    />
    <small>
      Translates OpenCode Chat text and tool calls through Codex Responses. Applies Codex compatibility shaping;
      unsupported controls and media are refused.
    </small>
  </div>
  <div class="form-field">
    <CheckField
      id="code-messages-to-codex"
      label="Translate Messages through Codex (for Claude Code)"
      bind:checked={messagesToCodex}
    />
    <small>
      Translates Anthropic Messages text and tool calls through Codex accounts. Applies Codex compatibility shaping;
      signed thinking and beta features are refused.
    </small>
  </div>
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

{#if showAntigravity}
  <div class="form-field">
    <CheckField
      id="code-chat-to-antigravity"
      label="Translate Chat through Antigravity"
      bind:checked={chatToAntigravity}
    />
    <small>
      Enables Gemini text and tool calls over Chat Completions through the Antigravity compatibility profile. Media and
      signed reasoning are refused.
    </small>
  </div>
{/if}
