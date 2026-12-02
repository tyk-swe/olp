import { getContext, setContext } from 'svelte';

export type CodeModeContext = {
  readonly projectId: string;
  readonly projectName: string;
  readonly allowed: boolean;
  readonly principal: string;
  readonly gatewayURL: string;
  setGatewayURL: (value: string) => void;
  setDraftDirty: (dirty: boolean) => void;
  openQuickSetup: () => void;
};

const CODE_MODE_CONTEXT = Symbol('code-mode-context');

export function setCodeModeContext(context: CodeModeContext): void {
  setContext(CODE_MODE_CONTEXT, context);
}

export function useCodeModeContext(): CodeModeContext {
  return getContext<CodeModeContext>(CODE_MODE_CONTEXT);
}
