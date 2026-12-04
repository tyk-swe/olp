import { nativeObject } from '#lib/nativeJson.js';
import type {
  FieldSchema,
  ProviderProfile,
  ProviderProfilePlugin
} from './providerProfiles';

export type PluginProfileGroup = {
  plugin: ProviderProfilePlugin;
  profiles: ProviderProfile[];
};

export function pluginProfileGroups(
  profiles: readonly ProviderProfile[]
): PluginProfileGroup[] {
  const groups = new Map<string, PluginProfileGroup>();
  for (const profile of profiles) {
    if (profile.kind !== 'plugin' || !profile.plugin) continue;
    const group = groups.get(profile.plugin.digest) ?? {
      plugin: profile.plugin,
      profiles: []
    };
    group.profiles.push(profile);
    groups.set(profile.plugin.digest, group);
  }
  return [...groups.values()];
}

export function declaresModels(
  configuration: {
    kind: string;
    profile_id?: string | null;
    profile_revision?: string | null;
  },
  profiles: readonly ProviderProfile[] | undefined
): boolean {
  if (configuration.kind !== 'plugin') return false;
  const profile = profiles?.find(
    (candidate) =>
      candidate.kind === 'plugin' &&
      candidate.id === configuration.profile_id &&
      candidate.revision === configuration.profile_revision
  );
  return !profile?.model_discovery;
}

const GENERATION_DIALECTS = [
  'openai-chat',
  'openai-responses',
  'anthropic-messages',
  'gemini-generate-content',
  'bedrock-converse'
];

export function vendorSpeaks(
  profile: Pick<ProviderProfile, 'dialect'>,
  dialects: readonly string[] | undefined
): boolean {
  return (
    !dialects ||
    dialects.length === 0 ||
    !GENERATION_DIALECTS.includes(profile.dialect) ||
    dialects.includes(profile.dialect)
  );
}

export function dialectSurface(
  dialect: string | undefined
): 'openai' | 'anthropic' | 'gemini' {
  if (dialect === 'anthropic-messages') return 'anthropic';
  if (dialect === 'gemini-generate-content') return 'gemini';
  return 'openai';
}

function schemaProperties(schema: unknown): Record<string, FieldSchema> {
  if (!nativeObject(schema) || !nativeObject(schema.properties)) return {};
  return schema.properties as Record<string, FieldSchema>;
}
export type PluginOptionField = {
  name: string;
  schema: FieldSchema;
  required: boolean;
};

export function pluginOptionFields(
  profile: Pick<ProviderProfile, 'options_schema'> | undefined
): PluginOptionField[] {
  const schema = profile?.options_schema;
  const required =
    nativeObject(schema) && Array.isArray(schema.required)
      ? schema.required
      : [];
  return Object.entries(schemaProperties(schema)).map(([name, field]) => ({
    name,
    schema: field,
    required: required.includes(name)
  }));
}
export function operationFields(
  profile: ProviderProfile,
  operation: string
): Record<string, FieldSchema> {
  return schemaProperties(
    schemaProperties(profile.default_schemas[operation]).values
  );
}
