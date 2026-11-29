<script lang="ts">
  import { stateTitle } from '#lib/format.js';
  import type { UserProfile } from '#lib/domain/profile/api.js';

  type Props = {
    profile: UserProfile;
    displayName: string;
    displayNameError: string;
    profileError: string;
    saving: boolean;
    onDisplayName: (value: string) => void;
    onSave: (event: SubmitEvent) => void | Promise<void>;
  };

  let {
    profile,
    displayName,
    displayNameError,
    profileError,
    saving,
    onDisplayName,
    onSave
  }: Props = $props();
</script>

<form class="card stack-card" onsubmit={onSave}>
  <h2>Profile details</h2>
  <div class="form-field">
    <label for="profile-name">Display name</label>
    <input
      id="profile-name"
      name="display_name"
      value={displayName}
      oninput={(event) => onDisplayName(event.currentTarget.value)}
      autocomplete="name"
      aria-describedby={displayNameError
        ? 'profile-name-help profile-name-error'
        : 'profile-name-help'}
      aria-invalid={Boolean(displayNameError)}
    />
    <small id="profile-name-help">
      Your email and fixed role are managed by an owner.
    </small>
    {#if displayNameError}<small id="profile-name-error" class="field-error">
        {displayNameError}
      </small>{/if}
  </div>
  <dl class="detail-list">
    <dt>Email</dt>
    <dd>{profile.email}</dd>
    <dt>Role</dt>
    <dd><span class="badge">{stateTitle(profile.role)}</span></dd>
  </dl>
  {#if profileError}<p id="profile-error" class="field-error" role="alert">
      {profileError}
    </p>{/if}
  <button
    class="button button-primary"
    type="submit"
    disabled={saving}
    aria-busy={saving}
  >
    {saving ? 'Saving…' : 'Save profile'}
  </button>
</form>

<style>
  .detail-list {
    margin: 0;
  }
</style>
