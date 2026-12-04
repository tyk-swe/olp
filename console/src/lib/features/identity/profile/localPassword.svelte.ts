import { notify } from '#lib/components/toasts.svelte.js';
import { useAction } from '#lib/editing/action.svelte.js';
import { formProblem } from '#lib/editing/validation.js';
import { errorMessage, isEtagMismatch } from '#lib/management/http.js';
import type { UserProfile } from '#lib/domain/profile/api.js';
import {
  beginIdentityReauthentication,
  changePassword,
  enrollPassword
} from '#lib/features/identity/profile/api.js';
import {
  ENROLLMENT_VERIFICATION_TTL_MS,
  ENROLLMENT_VERIFIED_MESSAGE
} from '#lib/features/identity/profile/recentAuthentication.js';
import {
  validateNewPassword,
  validatePassword
} from '#lib/features/identity/profile/validation.js';

type LocalPasswordDependencies = {
  profile: () => UserProfile | undefined;
  snapshotEtag: () => string | null;
  enrollmentNeeded: () => boolean;
  message: () => string;
  clearMessage: () => void;
  saved: (updated: UserProfile) => Promise<unknown>;
  conflicted: () => void;
};

const PASSWORD_COPY = {
  enroll: {
    saved:
      'Local password added. All previous sessions were revoked and this browser was rotated.',
    failed: 'The local password could not be added.'
  },
  change: {
    saved:
      'Password changed. All previous sessions were revoked and this browser was rotated.',
    failed: 'The password could not be changed.'
  }
} as const;

function useEnrollmentVerification(expired: () => void) {
  let verified = $state(false);
  let expiry: ReturnType<typeof setTimeout> | undefined;

  function cancel() {
    clearTimeout(expiry);
  }

  function clear() {
    cancel();
    verified = false;
  }

  function mark() {
    clear();
    verified = true;
    expiry = setTimeout(() => {
      verified = false;
      expired();
    }, ENROLLMENT_VERIFICATION_TTL_MS);
  }

  return {
    get verified() {
      return verified;
    },
    mark,
    clear,
    cancel
  };
}

function checkPasswordSave(
  enrolling: boolean,
  verified: boolean,
  etag: string | null,
  fields: {
    currentPassword: string;
    newPassword: string;
    confirmPassword: string;
  }
) {
  if (enrolling && !verified)
    return formProblem(
      'Verify your linked identity before adding a local password.'
    );
  if (!etag) return formProblem('Reload your profile before saving.');
  return enrolling
    ? validateNewPassword(fields.newPassword, fields.confirmPassword)
    : validatePassword(
        fields.currentPassword,
        fields.newPassword,
        fields.confirmPassword
      );
}

export function useLocalPassword(deps: LocalPasswordDependencies) {
  const action = useAction();
  const fields = $state({
    currentPassword: '',
    newPassword: '',
    confirmPassword: ''
  });
  const verification = useEnrollmentVerification(() => {
    if (deps.message() === ENROLLMENT_VERIFIED_MESSAGE) deps.clearMessage();
    action.check(
      formProblem(
        'Identity verification expired. Verify your linked identity again.'
      )
    );
  });

  async function save(event: SubmitEvent) {
    event.preventDefault();
    const profile = deps.profile();
    if (!profile) return;
    deps.clearMessage();
    const enrolling = deps.enrollmentNeeded();
    const copy = PASSWORD_COPY[enrolling ? 'enroll' : 'change'];
    const etag = deps.snapshotEtag();
    const checked = checkPasswordSave(
      enrolling,
      verification.verified,
      etag,
      fields
    );
    if (!action.check(checked) || !etag) return;
    const next = checked.value;
    const currentPassword = fields.currentPassword;
    let enrollmentSubmitted = false;
    await action.run(
      () => {
        const snapshot = { ...profile, etag };
        if (enrolling) {
          enrollmentSubmitted = true;
          return enrollPassword(snapshot, { new_password: next });
        }
        return changePassword(snapshot, {
          current_password: currentPassword,
          new_password: next
        });
      },
      async (updated) => {
        fields.currentPassword =
          fields.newPassword =
          fields.confirmPassword =
            '';
        verification.clear();
        notify(copy.saved);
        await deps.saved(updated);
      },
      {
        failure: (cause) => {
          if (enrollmentSubmitted) verification.clear();
          if (isEtagMismatch(cause)) {
            deps.conflicted();
            return '';
          }
          return errorMessage(cause, copy.failed);
        }
      }
    );
  }

  async function verify() {
    deps.clearMessage();
    await action.run(
      () => beginIdentityReauthentication('password_enrollment'),
      (url) => window.location.assign(url),
      {
        failure: (cause) =>
          errorMessage(cause, 'Identity verification could not start.')
      }
    );
  }

  return {
    action,
    fields,
    get verified() {
      return verification.verified;
    },
    markVerified: verification.mark,
    cancelExpiry: verification.cancel,
    save,
    verify
  };
}
