<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';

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

  const showCodex = $derived(
    hasCodex || chatToCodex || messagesToCodex || codexCLIIdentity
  );
  const showAntigravity = $derived(hasAntigravity || chatToAntigravity);
</script>

{#if showCodex}
  <div class="form-field">
    <label class="check-field">
      <input
        id="code-chat-to-codex"
        type="checkbox"
        bind:checked={chatToCodex}
      />
      Translate Chat through Codex (for OpenCode)
    </label>
    <small>
      Translates OpenCode Chat text and tool calls through Codex Responses.
      Applies Codex compatibility shaping; unsupported controls and media are
      refused.
    </small>
  </div>
  <div class="form-field">
    <label class="check-field">
      <input
        id="code-messages-to-codex"
        type="checkbox"
        bind:checked={messagesToCodex}
      />
      Translate Messages through Codex (for Claude Code)
    </label>
    <small>
      Translates Anthropic Messages text and tool calls through Codex accounts.
      Applies Codex compatibility shaping; signed thinking and beta features are
      refused.
    </small>
  </div>
  <div class="form-field">
    <label class="check-field">
      <input
        id="code-codex-cli-identity"
        type="checkbox"
        bind:checked={codexCLIIdentity}
      />
      Enable Codex CLI identity compatibility
    </label>
    <small>
      Normalizes Codex CLI identity headers and request structure on native
      Codex HTTP and WebSocket traffic.
    </small>
    {#if codexCLIIdentity}
      <Callout tone="warning">
        Using subscription accounts with Codex CLI identity compatibility may
        violate provider terms and risk account suspension. Review before
        publishing.
      </Callout>
    {/if}
  </div>
{/if}

{#if showAntigravity}
  <div class="form-field">
    <label class="check-field">
      <input
        id="code-chat-to-antigravity"
        type="checkbox"
        bind:checked={chatToAntigravity}
      />
      Translate Chat through Antigravity
    </label>
    <small>
      Enables Gemini text and tool calls over Chat Completions through the
      Antigravity compatibility profile. Media and signed reasoning are refused.
    </small>
  </div>
{/if}
