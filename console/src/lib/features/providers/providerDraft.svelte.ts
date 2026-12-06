import {
  ConfigurationDraft,
  type ConfigurationPatch
} from './configurationDraft.svelte';
import type { NativePath, NativeValue } from '#lib/nativeJson.js';
import type { ProviderAuthMode } from './providers';
import type { Provider, ProviderKind } from '#lib/domain/providers/api.js';
import type { ProviderDraft, ProviderEditValues } from './providerEditor';

function setProfileId(document: ConfigurationDraft, input: string): void {
  const previous = document.text(['profile_id']);
  const updates: ConfigurationPatch[] = [
    [['profile_id'], input || undefined],
    ...(previous !== input
      ? ([[['batch_storage'], null]] as ConfigurationPatch[])
      : [])
  ];
  document.patch(updates);
}

function readCredentialHeaders(document: ConfigurationDraft): string {
  const headers = document.at(['options', 'credential_headers']);
  return Array.isArray(headers)
    ? headers.filter((value) => typeof value === 'string').join(', ')
    : '';
}

function parseCredentialHeaders(headers: string): string[] {
  return headers
    .split(/[\n,]/)
    .map((header) => header.trim())
    .filter(Boolean);
}

type ProviderConfigurationAccess = Pick<
  ProviderEditValues,
  | 'endpoint'
  | 'apiVersion'
  | 'cloudRegion'
  | 'cloudProject'
  | 'deployment'
  | 'authMode'
  | 'profileId'
  | 'profileRevision'
  | 'options'
>;

type ProviderConfigurationAccessors = {
  readonly [K in keyof ProviderConfigurationAccess]: TypedPropertyDescriptor<
    ProviderConfigurationAccess[K]
  >;
};

function trimmedConfigurationText(
  document: ConfigurationDraft,
  path: NativePath
): TypedPropertyDescriptor<string> {
  return {
    get: () => document.text(path),
    set: (input) => document.set(path, input.trim() || null)
  };
}

function providerConfigurationAccessors(
  document: ConfigurationDraft
): ProviderConfigurationAccessors {
  const trimmed = (path: NativePath) =>
    trimmedConfigurationText(document, path);
  return {
    endpoint: trimmed(['endpoint']),
    apiVersion: trimmed(['api_version']),
    cloudRegion: trimmed(['cloud_region']),
    cloudProject: trimmed(['cloud_project']),
    deployment: trimmed(['deployment']),
    authMode: {
      get: () => document.text(['auth_mode']) as ProviderAuthMode,
      set: (input) => document.set(['auth_mode'], input)
    },
    profileId: {
      get: () => document.text(['profile_id']),
      set: (input) => setProfileId(document, input)
    },
    profileRevision: {
      get: () => document.text(['profile_revision']),
      set: (input) => document.set(['profile_revision'], input || undefined)
    },
    options: {
      get: () =>
        document.at(['options']) as Provider['configuration']['options'],
      set: (input) =>
        document.set(['options'], input as NativeValue | undefined)
    }
  };
}

export class ProviderEditDraft implements ProviderEditValues {
  readonly document: ConfigurationDraft;
  name = $state('');
  declare endpoint: string;
  declare apiVersion: string;
  declare cloudRegion: string;
  declare cloudProject: string;
  declare deployment: string;
  declare authMode: ProviderAuthMode;
  declare profileId: string;
  declare profileRevision: string;
  declare options: Provider['configuration']['options'];

  constructor(
    name: string,
    configuration: Provider['configuration'],
    lockedKind?: string
  ) {
    this.name = name;
    this.document = new ConfigurationDraft(configuration, lockedKind);
    Object.defineProperties(
      this,
      providerConfigurationAccessors(this.document)
    );
  }
}

export class ProviderCreateDraft implements ProviderDraft {
  readonly document: ConfigurationDraft;
  name = $state('');
  credential = $state('');
  useExternalCredential = $state(false);
  externalCredentialReference = $state('');
  model = $state('');
  projectId = $state('');
  declare endpoint: string;
  declare apiVersion: string;
  declare cloudRegion: string;
  declare cloudProject: string;
  declare deployment: string;
  declare authMode: ProviderAuthMode;
  declare profileId: string;
  declare profileRevision: string;
  declare options: Provider['configuration']['options'];

  constructor(configuration: Provider['configuration']) {
    this.document = new ConfigurationDraft(configuration);
    Object.defineProperties(
      this,
      providerConfigurationAccessors(this.document)
    );
  }

  get kind(): ProviderKind {
    return this.document.text(['kind']) as ProviderKind;
  }
  set kind(input: ProviderKind) {
    this.document.set(['kind'], input);
  }

  get presetId(): string {
    return this.document.text(['options', 'vendor_id']);
  }
  set presetId(vendor: string) {
    this.document.set(['options', 'vendor_id'], vendor || null);
  }

  get credentialHeaders(): string {
    return readCredentialHeaders(this.document);
  }
  set credentialHeaders(headers: string) {
    this.document.set(
      ['options', 'credential_headers'],
      parseCredentialHeaders(headers)
    );
  }
}
