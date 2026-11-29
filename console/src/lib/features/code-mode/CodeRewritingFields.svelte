<script lang="ts">
  let {
    modelRewriting = $bindable(),
    aliases = $bindable(),
    modelPools = $bindable(),
    recoveryAttempts = $bindable()
  }: {
    modelRewriting: boolean;
    aliases: string;
    modelPools: string;
    recoveryAttempts: number;
  } = $props();
</script>

<label class="check-field">
  <input
    id="code-model-rewriting"
    type="checkbox"
    bind:checked={modelRewriting}
  />
  Rewrite model identifiers using exact aliases or model pools
</label>
<div class="form-field">
  <label for="code-aliases">Exact model aliases</label>
  <textarea
    id="code-aliases"
    bind:value={aliases}
    rows="3"
    placeholder="team-code=native-model"></textarea>
  <small>
    One alias=native-model per line, each pointing at a listed model and shown
    in discovery and client setup after publishing. Repointing affects new
    conversations, and existing ones keep their pinned target while it stays
    published and authorized.
  </small>
</div>
<div class="form-field">
  <label for="code-model-pools">Model recovery pools</label>
  <textarea
    id="code-model-pools"
    bind:value={modelPools}
    rows="3"
    placeholder="team-code=native-model,alternate-model"></textarea>
  <small>
    One public-model=primary,alternate per line, with the public name's usual
    target first and distinct listed models in recovery order, preferring the
    pinned target. Substitution needs proven nonexecution, portable input, an
    eligible account, authorization and budget, never replays accepted,
    uncertain, opaque, socket-owned, child-bearing or multiple-model state, and
    is separate from paid fallback.
  </small>
</div>
<div class="form-field">
  <label for="code-recovery-attempts">Recovery attempts</label>
  <select id="code-recovery-attempts" bind:value={recoveryAttempts}>
    <option value={0}>Disabled</option>
    <option value={1}>One recovery attempt</option>
    <option value={2}>Two recovery attempts</option>
  </select>
  <small>
    Without a configured model pool, recovery keeps the exact model. Zero
    attempts disables automatic recovery.
  </small>
</div>
