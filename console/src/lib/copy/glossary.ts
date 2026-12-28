export type FieldCopy = { readonly label: string; readonly placeholder?: string; readonly hint: string };

export const SECTIONS = {
  agentToAgentTasks: 'Agent-to-agent tasks',
  pendingAgentSpend: 'Pending agent spend',
  telemetryExports: 'Telemetry exports',
  routingSavings: 'Routing savings',
  signedUsageRecords: 'Signed usage records',
  configurationImportExport: 'Import & export'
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
    emptyText: 'Estimated and settled agent spend appears here once tool or model runs execute.',
    itemSingular: 'pending spend record',
    itemPlural: 'pending spend records',
    runColumn: 'Run ID / API key',
    estimatedCostColumn: 'Estimated cost / charge',
    recordedCostColumn: 'Recorded cost / charge',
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
  },
  routingSavings: {
    loading: 'Loading routing savings…',
    caption: 'Routing savings by route',
    emptyTitle: 'No routing comparisons in this interval',
    emptyText: 'Try a wider interval or change the route filter.',
    strategyColumn: 'Strategy',
    shadowHeading: 'Shadow comparisons',
    shadowLoading: 'Loading shadow comparisons…',
    shadowEmptyTitle: 'No shadow comparisons in this interval',
    shadowEmptyText: 'Shadow comparisons will appear once mirrored traffic runs during this interval.'
  },
  signedUsageRecords: {
    createButton: 'New export',
    createDialogTitle: 'New signed usage export',
    loading: 'Loading signed usage records…',
    caption: 'Signed usage records and delivery counts',
    emptyTitle: 'No signed usage exports yet',
    emptyText: 'Configure a signed usage export to deliver cryptographically verifiable usage records.'
  },
  configurationImportExport: {
    exportHeading: 'Export',
    importHeading: 'Import',
    filePlaceholderLiteLLM: 'Paste a LiteLLM config.yaml, or choose a file',
    filePlaceholderPortkey: 'Paste a Portkey config.json, or choose a file',
    invalidJsonError: 'The configuration file is not valid JSON.',
    credentialSetupHeading: 'Credentials to connect after apply',
    credentialSetupNotice:
      'Exports never include credentials. After applying, add a credential for each provider below so it can start serving traffic.'
  },
  gatewayRestarts: {
    heading: 'Unclean gateway restarts',
    tableLabel: 'Unclean gateway restarts',
    loading: 'Loading unclean gateway restarts…',
    caption: 'Gateway restarts that exited without flushing request metadata and need review',
    emptyTitle: 'No unclean gateway restarts',
    emptyText: 'All gateway instances shut down cleanly or have been reviewed.',
    failure: 'Gateway restart history is unavailable.',
    pagesLabel: 'Unclean gateway restart pages',
    writerColumn: 'Metadata writer',
    writerClosed: 'Stopped',
    writerOpen: 'Active',
    acknowledgeButton: 'Mark reviewed',
    acknowledgingButton: 'Marking reviewed…',
    acknowledgeFailure: 'The restart incident could not be marked reviewed.',
    activeInstancesLabel: 'Active gateway sessions',
    unreviewedRestartsLabel: 'Unreviewed gateway restarts',
    uncertainRestartsLabel: 'Uncertain restart gaps',
    uncertainRestartsDescription: 'Unclean gateway restarts with an unknown exact count of lost usage records',
    completenessWarningTitle: 'Unclean gateway restarts make usage totals uncertain',
    completenessDetailSuffix: 'unclean gateway restarts'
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
  attemptId: {
    label: 'Attempt ID',
    placeholder: 'Paste an attempt ID',
    hint: 'Unique ID from a code-mode attempt card or request log.'
  },
  bindingId: {
    label: 'Binding ID',
    placeholder: 'Paste a binding ID',
    hint: 'Unique ID from a code-mode binding card to trace linked attempts.'
  },
  endUserHash: {
    label: 'End-user hash',
    placeholder: 'Paste a SHA-256 hash or "unidentified"',
    hint: 'SHA-256 hash of the end-user ID; look it up in Usage or Requests.'
  },
  endUserHashes: {
    label: 'End-user hashes',
    placeholder: 'Optional comma-separated SHA-256 hashes',
    hint: 'SHA-256 hashes of end-user IDs; look them up in Usage or Requests.'
  },
  allowedRemoteAgents: {
    label: 'Allowed remote agents',
    placeholder: 'Choose remote agents',
    hint: 'Agent-to-agent (A2A) agents this key can invoke.'
  },
  pairBudgetId: { label: 'Pair budget ID', hint: '64-character SHA-256 identifier used to scope shared pair budgets.' },
  agentCardHash: {
    label: 'Agent-card SHA-256 hash',
    hint: 'SHA-256 hash of the reviewed agent card JSON used to verify integrity.'
  },
  pricingRevisionId: { label: 'Pricing revision', hint: 'Published pricing revision from Pricing → Price changes.' },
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
  },
  signedRecordStreams: {
    label: 'Record streams (up to 4)',
    hint: 'Select up to four record streams to deliver to this destination.'
  },
  configurationFile: {
    label: 'Configuration file',
    placeholder: 'Paste an exported configuration file, or choose a file',
    hint: 'Paste JSON or YAML configuration, or upload a file from disk.'
  }
} as const satisfies Record<string, FieldCopy & { readonly lockedHint?: string }>;

export const ERROR_CLASS_LABELS = {
  upstream_error: 'Upstream error',
  upstream_unavailable: 'Upstream unavailable',
  upstream_rate_limit: 'Upstream rate limit',
  rate_limit_exceeded: 'Rate limit exceeded',
  gateway_timeout: 'Gateway timeout',
  request_timeout: 'Request timeout',
  invalid_request: 'Invalid request',
  invalid_api_key: 'Invalid API key',
  permission_denied: 'Permission denied',
  route_not_found: 'Route not found',
  route_forbidden: 'Route forbidden',
  budget_exhausted: 'Budget exhausted',
  cost_limit_exceeded: 'Cost limit exceeded',
  guardrail_blocked: 'Blocked by guardrail',
  content_filter: 'Content filtered',
  client_cancelled: 'Client cancelled'
} as const satisfies Readonly<Record<string, string>>;

export const BANNED_COPY_TERMS = [
  'sealed',
  'provisional exposure',
  'execution debit',
  'execution debits',
  'execution debit records',
  'bound violation',
  'authority update',
  'reconciliation pass',
  'reconciliation error',
  'olp job',
  'gateway epoch',
  'gateway epochs',
  'process epoch',
  'process epochs',
  'metadata epoch',
  'metadata epochs',
  'writer open',
  'writer closed',
  'acknowledge epoch',
  'fact exports',
  'signed export sink',
  'streams, maximum four',
  'configuration promotion',
  'upload artifact',
  'credential slots',
  'enroll a grant',
  'selector savings',
  'end-user digest',
  'blocked digests',
  'digest override'
] as const;
