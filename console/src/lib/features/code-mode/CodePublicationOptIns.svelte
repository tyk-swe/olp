<script lang="ts">
  let {
    chatToCodex = $bindable(),
    messagesToCodex = $bindable(),
    chatToAntigravity = $bindable(),
    codexCLIIdentity = $bindable()
  }: {
    chatToCodex: boolean;
    messagesToCodex: boolean;
    chatToAntigravity: boolean;
    codexCLIIdentity: boolean;
  } = $props();
</script>

<div class="form-field">
  <label class="check-field">
    <input id="code-chat-to-codex" type="checkbox" bind:checked={chatToCodex} />
    Translate Chat through Codex
  </label>
  <small>
    After publication, sends OpenCode Chat text and function tools through Codex
    Responses with low, medium or high reasoning effort. Signed reasoning,
    media, server-owned state and other unsupported required semantics are
    refused. Translation applies Codex compatibility shaping, model rewriting
    needs its own opt-in, and current OpenCode client and live subscription use
    are unqualified.
  </small>
</div>
<div class="form-field">
  <label class="check-field">
    <input
      id="code-messages-to-codex"
      type="checkbox"
      bind:checked={messagesToCodex}
    />
    Translate Messages through Codex
  </label>
  <small>
    After publication, sends Messages text and tool use through Codex accounts
    with explicit low, medium or high reasoning effort. Signed thinking, numeric
    reasoning budgets, beta features and other unsupported required semantics
    are refused. Translation applies Codex compatibility shaping independently
    of the Codex identity option, and model rewriting needs its own opt-in.
  </small>
</div>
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
    Enables the controlled Gemini text and function tool path after publication.
    The Antigravity compatibility profile shapes the upstream envelope and
    recognized client-identifying prompt phrases. Signed thought state,
    reasoning controls, media and server tools are refused, and current models
    and live subscription tool workflows are unqualified.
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
    Off by default and independent of translation. After publication, native
    Codex subscription HTTP and WebSocket requests use the Codex compatibility
    profile, which normalizes client identity headers and recognized request
    structure. This compatibility behavior may violate provider terms and risk
    account suspension, so review the change and risk before enabling and
    publishing. Route administrators authorize it for eligible accounts in the
    route pool.
  </small>
</div>
