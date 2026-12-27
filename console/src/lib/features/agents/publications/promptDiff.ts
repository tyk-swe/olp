import type { PromptDefinition } from './publicationApi.js';

export type DiffLineStatus = 'unchanged' | 'added' | 'removed';

export type DiffLine = { status: DiffLineStatus; text: string };

export type MessageDiffEntry = {
  index: number;
  status: 'unchanged' | 'modified' | 'added' | 'removed';
  leftRole: string | null;
  rightRole: string | null;
  roleChanged: boolean;
  leftLines: DiffLine[];
  rightLines: DiffLine[];
};

export type VariableDiffEntry = {
  name: string;
  status: 'unchanged' | 'added' | 'removed';
  leftType: string | null;
  rightType: string | null;
};

export type ParameterDiffEntry = {
  key: 'temperature' | 'top_p' | 'max_output_tokens';
  label: string;
  left: string | null;
  right: string | null;
  changed: boolean;
};

export type PromptDiff = {
  hasChanges: boolean;
  messages: MessageDiffEntry[];
  variables: VariableDiffEntry[];
  parameters: ParameterDiffEntry[];
};

const MAX_LCS_CELLS = 200_000;

export function diffLines(leftText: string, rightText: string): { left: DiffLine[]; right: DiffLine[] } {
  const a = leftText === '' ? [] : leftText.split('\n');
  const b = rightText === '' ? [] : rightText.split('\n');
  if (a.length === 0 && b.length === 0) return { left: [], right: [] };

  if (a.length * b.length > MAX_LCS_CELLS) {
    return {
      left: a.map((text) => ({ status: 'removed', text })),
      right: b.map((text) => ({ status: 'added', text }))
    };
  }

  const m = a.length;
  const n = b.length;
  const dp: Uint32Array[] = Array.from({ length: m + 1 }, () => new Uint32Array(n + 1));

  for (let i = m - 1; i >= 0; i--) {
    for (let j = n - 1; j >= 0; j--) {
      if (a[i] === b[j]) {
        dp[i][j] = dp[i + 1][j + 1] + 1;
      } else {
        dp[i][j] = dp[i + 1][j] >= dp[i][j + 1] ? dp[i + 1][j] : dp[i][j + 1];
      }
    }
  }

  const left: DiffLine[] = [];
  const right: DiffLine[] = [];
  let i = 0;
  let j = 0;
  while (i < m && j < n) {
    if (a[i] === b[j]) {
      left.push({ status: 'unchanged', text: a[i] });
      right.push({ status: 'unchanged', text: b[j] });
      i++;
      j++;
    } else if (dp[i + 1][j] >= dp[i][j + 1]) {
      left.push({ status: 'removed', text: a[i] });
      i++;
    } else {
      right.push({ status: 'added', text: b[j] });
      j++;
    }
  }
  while (i < m) {
    left.push({ status: 'removed', text: a[i] });
    i++;
  }
  while (j < n) {
    right.push({ status: 'added', text: b[j] });
    j++;
  }
  return { left, right };
}

function variableMap(definition: PromptDefinition | null | undefined): Map<string, string> {
  const result = new Map<string, string>();
  const schema = definition?.variable_schema;
  if (!schema) return result;
  for (const [name, prop] of Object.entries(schema.properties ?? {})) {
    result.set(name, prop?.type ?? 'string');
  }
  for (const name of schema.required ?? []) {
    if (!result.has(name)) result.set(name, 'string');
  }
  return result;
}

function formatParameter(value: number | undefined): string | null {
  return value === undefined ? null : String(value);
}

export function diffPromptDefinitions(
  left: PromptDefinition | null | undefined,
  right: PromptDefinition | null | undefined
): PromptDiff {
  const leftMessages = left?.messages ?? [];
  const rightMessages = right?.messages ?? [];
  const count = Math.max(leftMessages.length, rightMessages.length);
  const messages: MessageDiffEntry[] = [];

  for (let index = 0; index < count; index++) {
    const l = leftMessages[index];
    const r = rightMessages[index];
    if (l && !r) {
      messages.push({
        index,
        status: 'removed',
        leftRole: l.role,
        rightRole: null,
        roleChanged: true,
        leftLines: (l.content === '' ? [] : l.content.split('\n')).map((text) => ({ status: 'removed', text })),
        rightLines: []
      });
    } else if (!l && r) {
      messages.push({
        index,
        status: 'added',
        leftRole: null,
        rightRole: r.role,
        roleChanged: true,
        leftLines: [],
        rightLines: (r.content === '' ? [] : r.content.split('\n')).map((text) => ({ status: 'added', text }))
      });
    } else if (l && r) {
      const roleChanged = l.role !== r.role;
      const contentChanged = l.content !== r.content;
      const lines = contentChanged
        ? diffLines(l.content, r.content)
        : {
            left: (l.content === '' ? [] : l.content.split('\n')).map((text) => ({
              status: 'unchanged' as const,
              text
            })),
            right: (r.content === '' ? [] : r.content.split('\n')).map((text) => ({
              status: 'unchanged' as const,
              text
            }))
          };
      messages.push({
        index,
        status: roleChanged || contentChanged ? 'modified' : 'unchanged',
        leftRole: l.role,
        rightRole: r.role,
        roleChanged,
        leftLines: lines.left,
        rightLines: lines.right
      });
    }
  }

  const leftVars = variableMap(left);
  const rightVars = variableMap(right);
  const allVarNames = [...new Set([...leftVars.keys(), ...rightVars.keys()])].sort();
  const variables: VariableDiffEntry[] = allVarNames.map((name) => {
    const leftType = leftVars.get(name) ?? null;
    const rightType = rightVars.get(name) ?? null;
    const status = leftType && !rightType ? 'removed' : !leftType && rightType ? 'added' : 'unchanged';
    return { name, status, leftType, rightType };
  });

  const leftParams = left?.default_parameters;
  const rightParams = right?.default_parameters;
  const parameterDefs: readonly { key: ParameterDiffEntry['key']; label: string }[] = [
    { key: 'temperature', label: 'Temperature' },
    { key: 'top_p', label: 'Top P' },
    { key: 'max_output_tokens', label: 'Maximum output tokens' }
  ];
  const parameters: ParameterDiffEntry[] = parameterDefs.map(({ key, label }) => {
    const l = formatParameter(leftParams?.[key]);
    const r = formatParameter(rightParams?.[key]);
    return { key, label, left: l, right: r, changed: l !== r };
  });

  const hasChanges =
    messages.some((m) => m.status !== 'unchanged') ||
    variables.some((v) => v.status !== 'unchanged') ||
    parameters.some((p) => p.changed);

  return { hasChanges, messages, variables, parameters };
}
