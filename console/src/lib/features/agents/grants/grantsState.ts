import type { MCPServer } from '#lib/features/agents/servers/serverApi.js';

export type AuthorizationDraft = {
  delegatedIssuer: string;
  delegatedAudience: string;
  signingKey: string;
  entraIssuer: string;
  entraClientSecret: string;
  clientID: string;
  audience: string;
  scopes: string;
  authorizationEndpoint: string;
  tokenEndpoint: string;
  deviceEndpoint: string;
};

export type Fields = AuthorizationDraft & { keyID: string };

export type PageState = {
  selection: { readonly id: string };
  agentID: string;
  agentKeyID: string;
  server: MCPServer | null;
  fields: Fields;
};

export const authorizationDraft = (server: MCPServer | null): AuthorizationDraft => ({
  delegatedIssuer: server?.delegation?.issuer ?? '',
  delegatedAudience: server?.delegation?.audience ?? '',
  signingKey: '',
  entraIssuer: server?.oauth?.entra_obo?.issuer ?? '',
  entraClientSecret: '',
  clientID: server?.oauth?.client_id ?? '',
  audience: server?.oauth?.audience ?? '',
  scopes: server?.oauth?.scopes?.join(' ') ?? '',
  authorizationEndpoint: server?.oauth?.authorization_endpoint ?? '',
  tokenEndpoint: server?.oauth?.token_endpoint ?? '',
  deviceEndpoint: server?.oauth?.device_authorization_endpoint ?? ''
});

export const authorizationFields = (fields: Fields): AuthorizationDraft => ({
  delegatedIssuer: fields.delegatedIssuer,
  delegatedAudience: fields.delegatedAudience,
  signingKey: fields.signingKey,
  entraIssuer: fields.entraIssuer,
  entraClientSecret: fields.entraClientSecret,
  clientID: fields.clientID,
  audience: fields.audience,
  scopes: fields.scopes,
  authorizationEndpoint: fields.authorizationEndpoint,
  tokenEndpoint: fields.tokenEndpoint,
  deviceEndpoint: fields.deviceEndpoint
});

export const initialState = (): PageState => ({
  selection: { id: '' },
  agentID: '',
  agentKeyID: '',
  server: null,
  fields: { ...authorizationDraft(null), keyID: '' }
});
