<script lang="ts">
  import type { PublicationForm } from './form.js';

  let {
    form = $bindable(),
    canTrust,
    credential = $bindable(),
    removeCredential = $bindable(),
    entraClientSecret = $bindable()
  }: {
    form: PublicationForm;
    canTrust: boolean | undefined;
    credential: string;
    removeCredential: boolean;
    entraClientSecret: string;
  } = $props();

  const protocolLabels: Record<PublicationForm['protocol'], string> = {
    'a2a-1.0.0': 'A2A 1.0.0',
    'a2a-0.3.0': 'A2A 0.3.0'
  };
</script>

<div class="form-grid">
  <label class="form-field">
    Protocol contract
    <select bind:value={form.protocol}>
      {#each Object.entries(protocolLabels) as [value, label] (value)}
        <option {value}>{label}</option>
      {/each}
    </select>
  </label>
  <label class="form-field">
    Approved endpoint
    <input
      type="url"
      bind:value={form.endpoint}
      required
      disabled={!canTrust}
    />
  </label>
  <label class="form-field full">
    Reviewed agent-card SHA-256
    <input bind:value={form.cardDigest} required disabled={!canTrust} />
  </label>
  <label class="form-field">
    Pricing revision UUID
    <input bind:value={form.pricingRevision} required />
  </label>
  <label class="form-field">
    Finite maximum cost <input bind:value={form.maxCost} required />
  </label>
  <label class="form-field">
    Price per message
    <input inputmode="decimal" bind:value={form.messagePrice} />
    <small>Leave blank to disable sending, or enter 0 for free messages.</small>
  </label>
  <label class="form-field">
    Declared maximum remote work duration in seconds
    <input
      inputmode="numeric"
      pattern="[0-9]+"
      bind:value={form.remoteWorkBoundSeconds}
    />
    <small>
      The agent must enforce this bound itself. Budgeted calls require it.
    </small>
  </label>
  <label class="form-field">
    Maximum task continuations
    <input
      inputmode="numeric"
      pattern="[0-9]+"
      bind:value={form.maxTaskContinuations}
      placeholder="32"
    />
    <small>Limited to 128.</small>
  </label>
  <label class="form-field">
    Task deadline in seconds
    <input
      inputmode="numeric"
      pattern="[0-9]+"
      bind:value={form.taskDeadlineSeconds}
      placeholder="600"
    />
    <small>Limited to 3600 seconds.</small>
  </label>
  <label class="form-field full">
    Pinned toolset revision UUIDs
    <textarea bind:value={form.toolsetRevisions}></textarea>
  </label>
  <label class="form-field full">
    Pinned route revision UUIDs
    <textarea bind:value={form.routeRevisions}></textarea>
  </label>
  <label class="form-field full">
    Replacement bearer credential
    <input
      type="password"
      autocomplete="new-password"
      bind:value={credential}
      disabled={!canTrust || form.oauthEnabled}
    />
  </label>
</div>
<label class="check-field">
  <input
    type="checkbox"
    bind:checked={removeCredential}
    disabled={!canTrust || form.oauthEnabled}
  /> Remove credential
</label>
<fieldset disabled={!canTrust}>
  <legend>Personal OAuth authorization</legend>
  <label class="check-field">
    <input type="checkbox" bind:checked={form.oauthEnabled} /> Use OAuth grants
  </label>
  {#if form.oauthEnabled}
    <p class="section-help">
      OAuth replaces any saved bearer credential. Publishing needs a publicly
      readable agent card for publication and discovery. Task requests use the
      caller's grant.
    </p>
    <label class="check-field">
      <input type="checkbox" bind:checked={form.oauthEntra} /> Use Entra on-behalf-of
    </label>
    <div class="form-grid">
      {#if form.oauthEntra}
        <label class="form-field full">
          Workload issuer
          <input type="url" bind:value={form.oauthEntraIssuer} required />
        </label>
        <label class="form-field full">
          Replacement Entra client secret
          <input
            type="password"
            autocomplete="new-password"
            bind:value={entraClientSecret}
          />
          <small>
            Supply it when enabling Entra or changing its issuer, client ID, or
            token endpoint.
          </small>
        </label>
      {/if}
      <label class="form-field">
        Client ID <input bind:value={form.oauthClientID} required />
      </label>
      <label class="form-field">
        Audience <input bind:value={form.oauthAudience} required />
      </label>
      <label class="form-field full">
        Scopes <input bind:value={form.oauthScopes} required />
      </label>
      {#if !form.oauthEntra}
        <label class="form-field">
          Authorization endpoint
          <input
            type="url"
            bind:value={form.oauthAuthorizationEndpoint}
            required
          />
        </label>
      {/if}
      <label class="form-field">
        Token endpoint
        <input type="url" bind:value={form.oauthTokenEndpoint} required />
      </label>
      {#if !form.oauthEntra}
        <label class="form-field">
          Device authorization endpoint
          <input type="url" bind:value={form.oauthDeviceEndpoint} />
        </label>
      {/if}
    </div>
    <p class="section-help">
      To change the agent endpoint, remove OAuth and publish the new endpoint
      and card first. Then configure OAuth again.
    </p>
  {/if}
</fieldset>
<p class="section-help">
  Destination, card, and credential trust changes require installation access.
  Existing credentials are never displayed.
</p>

<style>
  fieldset {
    display: grid;
    gap: 1rem;
    min-width: 0;
    margin: 0;
    padding: 0;
  }
  legend {
    margin-bottom: 0.75rem;
    font-weight: 600;
  }
</style>
