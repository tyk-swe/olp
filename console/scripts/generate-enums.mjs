import { writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { consoleRoot, contract, generatedHeader } from './contract.mjs';

const { schemas } = contract.components;

const deref = (node) => {
  if (!node?.$ref?.startsWith('#/components/')) return node;
  const [kind, name] = node.$ref.slice('#/components/'.length).split('/');
  return deref(contract.components[kind]?.[name]);
};

const billingAuthMode = (credentialProperty) =>
  schemas.PutBillingImportRequest.properties.credential.oneOf.find(
    (variant) => variant.properties?.[credentialProperty]
  )?.properties.auth_mode;

const queryParameter = (path, name) =>
  deref(
    contract.paths[path].get.parameters
      .map(deref)
      .find((parameter) => parameter.in === 'query' && parameter.name === name)?.schema
  );

const enums = {
  ADMISSION_PRIORITIES: schemas.AdmissionPriority,
  AWS_BILLING_AUTH_MODES: billingAuthMode('access_key_id'),
  AZURE_BILLING_AUTH_MODES: billingAuthMode('client_secret'),
  CAPABILITY_MODES: schemas.ConfigurationCapabilityEntry.properties.mode,
  CAPTURE_PARTS: schemas.CapturePolicy.properties.include.items,
  CAPTURE_REDACTOR_TYPES: schemas.CaptureRedactorRevision.properties.type,
  CATALOG_SDKS: schemas.CatalogSample.properties.sdk,
  CODE_RESEARCH_SERVICES: schemas.CodeResearchTools.properties.services.items,
  EXTERNAL_CREDENTIAL_STORES: schemas.ExternalCredentialReference.properties.store,
  FIXED_ROLES: schemas.ProvisionUserRequest.properties.role,
  GENERATION_DIALECTS: schemas.GenerationDialect,
  GOOGLE_BILLING_AUTH_MODES: billingAuthMode('service_account'),
  GUARDRAIL_ACTIONS: schemas.GuardrailPolicyEntry.properties.action,
  GUARDRAIL_ATTACHMENT_SCOPES: schemas.GuardrailAttachment.properties.scope,
  GUARDRAIL_PHASES: schemas.GuardrailPolicyEntry.properties.phase,
  GUARDRAIL_TYPES: schemas.CreateGuardrailRequest.properties.type,
  LIMITS_OUTAGE_POLICIES: schemas.ConfigurationGuardrail.properties.on_error,
  MEDIA_JOB_LIFECYCLES: schemas.MediaJobLifecycle,
  MEDIA_JOB_STATES: schemas.MediaJobState,
  OPERATION_KINDS: schemas.OperationKind,
  PASSTHROUGH_METHODS: schemas.PassthroughConfig.properties.methods.items,
  PROMPT_CACHE_POSITIONS: schemas.PromptCachePolicy.properties.positions.items,
  PROVIDER_RESOURCE_KINDS: queryParameter('/api/v1/provider-resources', 'kind'),
  PROVIDER_RESOURCE_STATES: queryParameter('/api/v1/provider-resources', 'state'),
  RESPONSE_CACHE_OPERATIONS: schemas.ResponseCachePolicy.properties.operations.items,
  RETRY_CLASSES: schemas.RouteRetry.propertyNames,
  SIGNATURE_ALGORITHMS: schemas.WorkloadIssuerWrite.properties.algorithms.items,
  SIGNED_SINK_STREAMS: schemas.CreateSinkRequest.properties.streams.items,
  SIMULATION_DIALECTS: schemas.SimulationDialect,
  USAGE_DIMENSIONS: queryParameter('/api/v1/usage/breakdown', 'dimension')
};

function declaration([name, schema]) {
  const values = deref(schema)?.enum;
  if (!values?.every((value) => typeof value === 'string')) {
    throw new Error(`${name} is not a string enum in the management contract`);
  }
  const items = values.map((value) => JSON.stringify(value)).join(', ');
  return `export const ${name} = [${items}] as const;`;
}

const target = join(consoleRoot, 'src/lib/management/enums.ts');
const source = `${generatedHeader('generate-enums.mjs')}${Object.entries(enums).map(declaration).join('\n\n')}\n`;
await writeFile(target, source);
