export type RetainedField = 'hint' | 'evidence';

export const reconciliationServerFields: Readonly<Record<string, RetainedField>> = { upstream_id: 'hint' };

export const evidenceServerFields: Readonly<Record<string, RetainedField>> = {
  evidence: 'evidence',
  quantities: 'evidence',
  model: 'evidence'
};
