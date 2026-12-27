<script lang="ts">
  import InputField from '#lib/components/InputField.svelte';
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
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

  let { profile, displayName, displayNameError, profileError, saving, onDisplayName, onSave }: Props = $props();
</script>

<form class="card stack-card" onsubmit={onSave}>
  <h2>Profile details</h2>
  <InputField
    label="Display name"
    name="display_name"
    value={displayName}
    oninput={(event) => onDisplayName(event.currentTarget.value)}
    autocomplete="name"
    error={displayNameError}
  />
  <dl class="detail-list">
    <dt>Email</dt>
    <dd>{profile.email}</dd>
    <dt>Role</dt>
    <dd><StatusBadge label={stateTitle(profile.role)} /></dd>
  </dl>
  <FormErrorSummary message={profileError} flush />
  <Button variant="primary" busy={saving} type="submit">
    {saving ? 'Saving…' : 'Save profile'}
  </Button>
</form>

<style>
  .detail-list {
    margin: 0;
  }
</style>
