const root = ['guardrails'] as const;

export const guardrailKeys = {
  root,
  credentials: () => [...root, 'credentials'] as const,
  definitions: () => [...root, 'definitions'] as const,
  policies: () => [...root, 'policies'] as const,
  attachments: () => [...root, 'attachments'] as const,
  preview: <Input>(input: Input) => [...root, 'preview', input] as const
};
