import { stateTitle } from '#lib/format.js';
import { GUARDRAIL_TYPES } from '#lib/management/enums.js';

export type GuardrailType = (typeof GUARDRAIL_TYPES)[number];

export type GuardrailGroup = 'Built-in checks' | 'Gateway and model checks' | 'External providers';

export type GuardrailTypeMeta = { readonly label: string; readonly group: GuardrailGroup };

export type GuardrailTypeOptionGroup = {
  readonly label: GuardrailGroup;
  readonly options: readonly { readonly value: GuardrailType; readonly label: string }[];
};

export const GUARDRAIL_TYPE_GROUPS: readonly GuardrailGroup[] = [
  'Built-in checks',
  'Gateway and model checks',
  'External providers'
];

export const GUARDRAIL_TYPE_META: Readonly<Record<GuardrailType, GuardrailTypeMeta>> = {
  // Built-in checks
  'builtin.keywords': { label: 'Keyword match', group: 'Built-in checks' },
  'builtin.regex': { label: 'Regex rules', group: 'Built-in checks' },
  'builtin.pii': { label: 'PII detection', group: 'Built-in checks' },
  'builtin.secrets': { label: 'Secrets detection', group: 'Built-in checks' },
  'builtin.schema': { label: 'JSON Schema', group: 'Built-in checks' },
  'builtin.tools': { label: 'Tool controls', group: 'Built-in checks' },
  'builtin.code_execution': { label: 'Code execution', group: 'Built-in checks' },
  'builtin.tool_permission': { label: 'Tool permissions', group: 'Built-in checks' },

  // Gateway and model checks
  model: { label: 'Model evaluator', group: 'Gateway and model checks' },
  decision_model: { label: 'Decision model', group: 'Gateway and model checks' },
  semantic_guard: { label: 'Semantic guard', group: 'Gateway and model checks' },
  typesafe: { label: 'TypeSafe', group: 'Gateway and model checks' },
  plugin: { label: 'WASM plugin', group: 'Gateway and model checks' },

  // External providers
  webhook: { label: 'Webhook', group: 'External providers' },
  bedrock: { label: 'Amazon Bedrock Guardrails', group: 'External providers' },
  'azure.content_safety': { label: 'Azure AI Content Safety', group: 'External providers' },
  'azure.prompt_shields': { label: 'Azure Prompt Shields', group: 'External providers' },
  model_armor: { label: 'Google Cloud Model Armor', group: 'External providers' },
  lakera: { label: 'Lakera Guard', group: 'External providers' },
  lakera_v1: { label: 'Lakera Guard (v1)', group: 'External providers' },
  presidio: { label: 'Microsoft Presidio', group: 'External providers' },
  aim: { label: 'Aim Security', group: 'External providers' },
  akto: { label: 'Akto', group: 'External providers' },
  alice: { label: 'Alice', group: 'External providers' },
  aporia: { label: 'Aporia', group: 'External providers' },
  cato_networks: { label: 'Cato Networks', group: 'External providers' },
  cisco_ai_defense: { label: 'Cisco AI Defense', group: 'External providers' },
  compresr: { label: 'Compresr', group: 'External providers' },
  conduct: { label: 'Conduct', group: 'External providers' },
  crowdstrike_aidr: { label: 'CrowdStrike AIDR', group: 'External providers' },
  deepkeep: { label: 'DeepKeep', group: 'External providers' },
  dynamoai: { label: 'DynamoAI', group: 'External providers' },
  enkryptai: { label: 'Enkrypt AI', group: 'External providers' },
  generic_guardrail_api: { label: 'Generic Guardrail API', group: 'External providers' },
  grayswan: { label: 'Gray Swan', group: 'External providers' },
  guardrails_ai: { label: 'Guardrails AI', group: 'External providers' },
  headroom: { label: 'Headroom', group: 'External providers' },
  hiddenlayer: { label: 'HiddenLayer', group: 'External providers' },
  ibm_guardrails: { label: 'IBM Guardrails', group: 'External providers' },
  javelin: { label: 'Javelin', group: 'External providers' },
  lasso: { label: 'Lasso Security', group: 'External providers' },
  microsoft_purview: { label: 'Microsoft Purview', group: 'External providers' },
  noma: { label: 'Noma Security', group: 'External providers' },
  noma_v2: { label: 'Noma Security (v2)', group: 'External providers' },
  onyx: { label: 'Onyx', group: 'External providers' },
  openai_moderation: { label: 'OpenAI Moderation', group: 'External providers' },
  ovalix: { label: 'Ovalix', group: 'External providers' },
  pangea: { label: 'Pangea', group: 'External providers' },
  panw_prisma_airs: { label: 'Palo Alto Prisma AIRS', group: 'External providers' },
  pillar: { label: 'Pillar Security', group: 'External providers' },
  prompt_security: { label: 'Prompt Security', group: 'External providers' },
  promptguard: { label: 'PromptGuard', group: 'External providers' },
  qostodian_nexus: { label: 'Qostodian Nexus', group: 'External providers' },
  qualifire: { label: 'Qualifire', group: 'External providers' },
  repelloai: { label: 'Repello AI', group: 'External providers' },
  rubrik: { label: 'Rubrik', group: 'External providers' },
  singulr: { label: 'Singulr', group: 'External providers' },
  straiker: { label: 'Straiker', group: 'External providers' },
  vigil_guard: { label: 'Vigil Guard', group: 'External providers' },
  xecguard: { label: 'XecGuard', group: 'External providers' },
  zscaler_ai_guard: { label: 'Zscaler AI Guard', group: 'External providers' }
};

export const GUARDRAIL_TYPE_OPTION_GROUPS: readonly GuardrailTypeOptionGroup[] = GUARDRAIL_TYPE_GROUPS.map((group) => ({
  label: group,
  options: GUARDRAIL_TYPES.filter((type) => GUARDRAIL_TYPE_META[type].group === group).map((type) => ({
    value: type,
    label: GUARDRAIL_TYPE_META[type].label
  }))
}));

export function guardrailTypeLabel(type: string | null | undefined): string {
  const value = type?.trim();
  if (!value) return 'Unknown check';
  const entry = (GUARDRAIL_TYPE_META as Readonly<Record<string, GuardrailTypeMeta | undefined>>)[value];
  if (entry) return entry.label;
  return stateTitle(value.replaceAll('.', ' '));
}
