import type { Validation } from '#lib/editing/validation.js';
import { agentSubmissionFingerprint } from './lifecycle';

export function validateAgentDefinition(
  route: string,
  definition: string
): Validation<string, 'definition'> {
  const parsed = agentSubmissionFingerprint(route, definition);
  return parsed.ok
    ? parsed
    : {
        ok: false,
        fieldErrors: {
          definition:
            parsed.formError ?? 'The resource request could not be completed.'
        }
      };
}
