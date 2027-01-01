import { onDestroy } from 'svelte';
import { useMutation } from '#lib/editing/action.svelte.js';
import { errorMessage } from '#lib/management/http.js';
import {
  agentSubmissionFingerprint,
  prepareAgentRequest,
  ResourceRequestError,
  runAgentRequest,
  type AgentRequest
} from './lifecycle';

export const defaultAgentDefinition =
  '{\n  "description": "My agent",\n  "system_instruction": "Give concise answers."\n}';

export type AgentResourceResult = Awaited<ReturnType<typeof runAgentRequest>>;

export type AgentExecutionOptions = {
  key?: string;
  onInvalidField?: () => void;
  onStart?: () => void;
  onResponse?: (response: AgentResourceResult) => void;
  onError?: (error: ResourceRequestError) => void;
};

export function useAgentResourceExecutor() {
  const mutation = useMutation<'definition'>();
  let controller: AbortController | undefined;

  function abort() {
    controller?.abort();
    controller = undefined;
  }

  onDestroy(() => {
    abort();
  });

  async function execute(request: AgentRequest, options: AgentExecutionOptions = {}): Promise<boolean> {
    if (mutation.busy) return false;
    const fingerprint =
      request.action === 'create' ? agentSubmissionFingerprint(request.route ?? '', request.body ?? '') : null;
    if (fingerprint && !mutation.check(fingerprint)) {
      options.onInvalidField?.();
      return false;
    }
    const prepared = prepareAgentRequest(request);
    if (!mutation.check(prepared)) return false;

    const owner = new AbortController();
    controller = owner;
    options.onStart?.();

    const accept = (response: AgentResourceResult) => {
      options.onResponse?.(response);
    };

    const feedback = {
      key: options.key ?? (request.action === 'list' && request.pageToken ? 'list-next' : request.action),
      failure: (cause: unknown) => {
        if (owner.signal.aborted) return '';
        if (cause instanceof ResourceRequestError) {
          if (cause.definitiveMutationRejection) mutation.reset();
          options.onError?.(cause);
        }
        return errorMessage(cause, 'The resource request could not be completed.');
      }
    };

    const succeeded = fingerprint
      ? await mutation.submit(
          [fingerprint.value, request.apiKey.trim()],
          (_intent, submissionKey) => runAgentRequest(prepared.value, { submissionKey, signal: owner.signal }),
          accept,
          feedback
        )
      : await mutation.run(() => runAgentRequest(prepared.value, { signal: owner.signal }), accept, feedback);

    if (controller === owner) controller = undefined;
    return succeeded;
  }

  return {
    get busy() {
      return mutation.busy;
    },
    get key() {
      return mutation.key;
    },
    get error() {
      return mutation.error;
    },
    get fieldErrors() {
      return mutation.fieldErrors;
    },
    dismiss: mutation.dismiss,
    reset: mutation.reset,
    abort,
    execute
  };
}
