import type { RetrievalBinding, RetrievalBindingInput } from './api';
import type { RetrievalBindingForm } from './lifecycle';

export const retrievalBackendLabels: Readonly<Record<RetrievalBindingInput['backend'], string>> = {
  bedrock_knowledge_base: 'Bedrock Knowledge Bases',
  vertex_rag: 'Vertex RAG Engine',
  azure_ai_search: 'Azure AI Search'
};

export type RetrievalBindingField = Exclude<keyof RetrievalBindingForm, 'route' | 'backend' | 'enabled'>;

export const retrievalBindingServerFields: Readonly<Record<string, RetrievalBindingField>> = {
  name: 'name',
  project_id: 'project',
  target_id: 'target',
  backend_resource: 'resource',
  fields: 'fields',
  key_grants: 'grants'
};

export function retrievalBindingForm(binding: RetrievalBinding | null): RetrievalBindingForm {
  return {
    project: binding?.project_id ?? '',
    name: binding?.name ?? '',
    route: binding?.route ?? '',
    target: binding?.target_id ?? '',
    backend: binding?.backend ?? 'bedrock_knowledge_base',
    resource: binding?.backend_resource ?? '',
    enabled: binding?.enabled ?? false,
    fields: JSON.stringify(binding?.fields ?? {}, null, 2),
    grants: binding?.key_grants.join('\n') ?? ''
  };
}
