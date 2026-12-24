export type FieldCopy = { readonly label: string; readonly placeholder?: string; readonly hint: string };

export const SECTIONS = {
  agentToAgentTasks: 'Agent-to-agent tasks',
  pendingAgentSpend: 'Pending agent spend',
  telemetryExports: 'Telemetry exports'
} as const;

export const SECTION_COPY = {
  agentToAgentTasks: {
    singular: 'Agent-to-agent task',
    backLabel: 'All agent-to-agent tasks',
    loading: 'Loading agent-to-agent tasks…',
    emptyTitle: 'No agent-to-agent tasks in this view',
    pagesLabel: 'Agent-to-agent task pages'
  },
  pendingAgentSpend: {
    loading: 'Loading pending agent spend…',
    emptyTitle: 'No pending agent spend records',
    limitExceededColumn: 'Limit exceeded',
    pagesLabel: 'Pending agent spend pages'
  },
  telemetryExports: {
    createButton: 'New telemetry export',
    createDialogTitle: 'New telemetry export',
    editDialogTitle: 'Edit telemetry export',
    loading: 'Loading telemetry exports…',
    errorTitle: 'Telemetry exports are unavailable.',
    emptyTitle: 'No telemetry exports yet'
  }
} as const;

export const SECRETS = {
  writeOnlyHint: 'Encrypted at rest and never shown again.',
  channelWebhookPlaceholder: 'Full tokenized webhook URL',
  channelWebhookHint: 'Encrypted at rest and never shown again; must match URL origin.',
  routingKeyPlaceholder: 'PagerDuty Events API routing key',
  smtpPasswordPlaceholder: 'Optional',
  credentialJsonPlaceholder: 'Optional JSON credential object',
  credentialJsonReplacePlaceholder: 'Optional replacement; blank keeps the current one',
  encryptedSecretNoun: 'encrypted secret'
} as const;

export const FIELDS = {
  focusCostBasis: {
    label: 'FOCUS cost basis',
    hint: 'FinOps Open Cost and Usage Specification (FOCUS) billing basis.',
    lockedHint: 'FinOps Open Cost and Usage Specification (FOCUS) basis; locked after creation.'
  },
  focusStartDate: { label: 'FOCUS start date', hint: 'Optional start date within the retained billing window.' },
  cloudEventsSource: {
    label: 'CloudEvents source',
    placeholder: 'https://example.com/olp',
    hint: 'URI identifying this gateway in CloudEvents envelopes.'
  },
  endUserHash: { label: 'End-user hash', hint: 'SHA-256 hash of the end-user ID; look it up in Usage or Requests.' },
  endUserHashes: {
    label: 'End-user hashes',
    placeholder: 'Optional comma-separated SHA-256 hashes',
    hint: 'SHA-256 hashes of end-user IDs; look them up in Usage or Requests.'
  },
  allowedRemoteAgents: {
    label: 'Allowed remote agents',
    placeholder: 'Agent UUIDs separated by commas',
    hint: 'Agent-to-agent (A2A) agents this key can invoke.'
  },
  pairBudgetId: { label: 'Pair budget ID', hint: '64-character SHA-256 identifier used to scope shared pair budgets.' },
  agentCardHash: {
    label: 'Agent-card SHA-256 hash',
    hint: 'SHA-256 hash of the reviewed agent card JSON used to verify integrity.'
  },
  pricingRevisionId: {
    label: 'Pricing revision ID',
    hint: 'UUID of the published pricing revision from Pricing → Price changes.'
  },
  jwksUrl: { label: 'JWKS URL', hint: 'JSON Web Key Set URL fetched through the gateway outbound network policy.' },
  claimMappings: {
    label: 'Claim mappings (JSON)',
    hint: 'Ordered exact matches using RFC 6901 JSON pointer paths (for example, /sub); first match wins.'
  },
  endUserIdentifierSource: {
    label: 'Identifier source',
    hint: 'Machine token (max 128 chars); only its SHA-256 hash is retained, never the raw ID.'
  },
  allowedAttributionKeys: {
    label: 'Allowed attribution keys',
    hint: 'Comma-separated keys allowed in the X-OLP-Attribution request header for cost tracking; blank rejects all.'
  }
} as const satisfies Record<string, FieldCopy & { readonly lockedHint?: string }>;

export const BANNED_COPY_TERMS = [
  'sealed',
  'provisional exposure',
  'execution debit records',
  'bound violation'
] as const;
