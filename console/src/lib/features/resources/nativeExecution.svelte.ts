import { onDestroy } from 'svelte';
import { notify } from '#lib/components/toasts.svelte.js';
import { useMutation } from '#lib/editing/action.svelte.js';
import { errorMessage } from '#lib/management/http.js';
import { ResourceRequestError } from './lifecycle';
import {
  nativeResourceFingerprint,
  prepareNativeResourceRequest,
  runNativeResourceRequest,
  type NativeResourceRequest,
  type NativeResourceResult,
  type PreparedNativeResourceRequest
} from './nativeLifecycle';

export type NativeDownload = { url: string; name: string; bytes: number };

export type NativeExecutionOptions = {
  key?: string;
  confirm?: (prepared: PreparedNativeResourceRequest) => Promise<boolean>;
  onStart?: () => void;
  onResponse?: (response: NativeResourceResult) => void;
  onError?: (error: ResourceRequestError) => void;
};

export function useNativeResourceExecutor() {
  const mutation = useMutation();
  let controller: AbortController | undefined;
  let download = $state<NativeDownload | null>(null);

  function clearDownload() {
    if (download) {
      URL.revokeObjectURL(download.url);
      download = null;
    }
  }

  function abort() {
    controller?.abort();
    controller = undefined;
  }

  onDestroy(() => {
    abort();
    clearDownload();
  });

  async function execute(request: NativeResourceRequest, options: NativeExecutionOptions = {}): Promise<boolean> {
    if (mutation.busy) return false;
    const requestedId = request.id.trim();
    const prepared = prepareNativeResourceRequest(request);
    if (!mutation.check(prepared)) return false;
    if (options.confirm && !(await options.confirm(prepared.value))) return false;

    const owner = new AbortController();
    controller = owner;
    clearDownload();
    options.onStart?.();

    const accept = (response: NativeResourceResult) => {
      if (response.download) {
        download = {
          url: URL.createObjectURL(response.download),
          name: `${requestedId || request.endpoint.kind}.bin`,
          bytes: response.download.size
        };
        notify('File content is ready to download.');
      }
      options.onResponse?.(response);
    };

    const feedback = {
      key: options.key ?? request.endpoint.action,
      failure: (cause: unknown) => {
        if (owner.signal.aborted) return '';
        if (cause instanceof ResourceRequestError) {
          if (cause.definitiveMutationRejection) mutation.reset();
          options.onError?.(cause);
        }
        return errorMessage(cause, 'The resource operation could not be completed.');
      }
    };

    let succeeded = false;
    if (request.endpoint.method === 'GET') {
      succeeded = await mutation.run(
        () => runNativeResourceRequest(prepared.value, { signal: owner.signal }),
        accept,
        feedback
      );
    } else {
      let fingerprint: string | undefined;
      const hashed = await mutation.run(
        async () => {
          fingerprint = await nativeResourceFingerprint(prepared.value);
          owner.signal.throwIfAborted();
        },
        undefined,
        feedback
      );
      if (hashed && fingerprint !== undefined) {
        succeeded = await mutation.submit(
          [fingerprint, prepared.value.apiKey],
          (_input, submissionKey) => runNativeResourceRequest(prepared.value, { submissionKey, signal: owner.signal }),
          accept,
          feedback
        );
      }
    }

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
    get download() {
      return download;
    },
    dismiss: mutation.dismiss,
    reset: mutation.reset,
    clearDownload,
    abort,
    execute
  };
}
