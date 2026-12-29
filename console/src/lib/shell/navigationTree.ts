import { resolve } from '$app/paths';
import type { Path } from '$app/types';
import type { IconName } from '#lib/components/icons.js';
import type { TabLink } from '#lib/components/tabLinks.js';
import { SECTIONS } from '#lib/copy/glossary.js';
import type { ManagementRoute } from '#lib/management/requirements.js';

export type NavigationLeaf = TabLink & { readonly route?: ManagementRoute };

export type NavigationItem = NavigationLeaf & { readonly icon: IconName; readonly tabs?: readonly NavigationLeaf[] };

export type NavigationSection = {
  readonly id: string;
  readonly label: string;
  readonly defaultExpanded?: boolean;
  readonly optional?: boolean;
  readonly items: readonly NavigationItem[];
};

type ItemOptions = { readonly route?: ManagementRoute; readonly tabs?: readonly NavigationLeaf[] };

export const tab = (label: string, path: Path, route?: ManagementRoute): NavigationLeaf => ({
  label,
  href: resolve(path),
  ...(route ? { route } : {})
});

const item = (label: string, path: Path, icon: IconName, { route, tabs }: ItemOptions = {}): NavigationItem => ({
  label,
  href: resolve(path),
  icon,
  ...(route ? { route } : {}),
  ...(tabs ? { tabs } : {})
});

export const OVERVIEW: NavigationItem = item('Overview', '', 'overview');

export const PLAYGROUND: NavigationItem = item('Playground', 'playground', 'playground', {
  route: 'POST /api/v1/playground'
});

export const SETTINGS: NavigationItem = item('Settings', 'settings', 'settings', {
  tabs: [
    tab('General', 'settings/general', 'GET /api/v1/settings'),
    tab('Sign-in & security', 'settings/security', 'GET /api/v1/settings'),
    tab('Data retention', 'settings/retention', 'GET /api/v1/settings'),
    tab('Default routing', 'settings/routing', 'GET /api/v1/settings'),
    tab(SECTIONS.configurationImportExport, 'settings/configuration', 'GET /api/v1/configuration/export')
  ]
});

export const PROFILE: NavigationItem = item('Your profile', 'settings/profile', 'access');

export const NAVIGATION_SECTIONS: readonly NavigationSection[] = [
  {
    id: 'gateway',
    label: 'Gateway',
    defaultExpanded: true,
    items: [
      item('Providers', 'providers', 'provider', { route: 'GET /api/v1/providers' }),
      item('Models', 'models', 'model', {
        tabs: [
          tab('Provider models', 'models', 'GET /api/v1/provider-models'),
          tab('Published catalog', 'models/catalog', 'GET /api/v1/catalog')
        ]
      }),
      item('Routes', 'routes', 'route', { route: 'GET /api/v1/routes' }),
      item('Guardrails', 'guardrails', 'guardrail', {
        tabs: [
          tab('Checks', 'guardrails/checks', 'GET /api/v1/guardrails'),
          tab('Policies', 'guardrails/policies', 'GET /api/v1/guardrail-policies'),
          tab('Where they apply', 'guardrails/attachments', 'GET /api/v1/guardrail-attachments'),
          tab('Analytics', 'guardrails/analytics', 'GET /api/v1/usage/guardrails')
        ]
      }),
      item('Plugins', 'plugins', 'plugin', { route: 'GET /api/v1/plugins' })
    ]
  },
  {
    id: 'observe',
    label: 'Observe',
    defaultExpanded: true,
    items: [
      item('Requests', 'requests', 'request', { route: 'GET /api/v1/requests' }),
      item('Health', 'health', 'health', { route: 'GET /api/v1/health/ready' }),
      item('Audit log', 'audit', 'audit', { route: 'GET /api/v1/audit' }),
      item('Notifications', 'notifications', 'bell', {
        tabs: [
          tab('Alerts', 'notifications/alerts', 'GET /api/v1/notifications/alerts'),
          tab('Destinations', 'notifications/destinations', 'GET /api/v1/notifications/destinations'),
          tab('Rules', 'notifications/rules', 'GET /api/v1/notifications/rules'),
          tab('Delivery log', 'notifications/deliveries', 'GET /api/v1/notifications/deliveries')
        ]
      }),
      item('Exports', 'exports', 'export', {
        tabs: [
          tab(SECTIONS.telemetryExports, 'exports/telemetry', 'GET /api/v1/observability/sinks'),
          tab('Prompt capture', 'exports/capture', 'GET /api/v1/observability/capture-policies'),
          tab(SECTIONS.signedUsageRecords, 'exports/signed', 'GET /api/v1/sinks')
        ]
      }),
      item('Batch jobs', 'batch-jobs', 'box', { route: 'GET /api/v1/batch-jobs' }),
      item('Media jobs', 'media-jobs', 'media', { route: 'GET /api/v1/media-jobs' }),
      item('Provider resources', 'provider-resources', 'box', {
        tabs: [
          tab('Inventory', 'provider-resources', 'GET /api/v1/provider-resources'),
          tab('Retrieval bindings', 'provider-resources/retrieval-bindings', 'GET /api/v1/retrieval-bindings')
        ]
      })
    ]
  },
  {
    id: 'spend',
    label: 'Spend',
    defaultExpanded: true,
    items: [
      item('Usage', 'usage', 'usage', {
        tabs: [
          tab('Summary', 'usage', 'GET /api/v1/usage/summary'),
          tab(SECTIONS.routingSavings, 'usage/routing', 'GET /api/v1/usage/selector-savings'),
          tab('Reconciliation', 'usage/reconciliation', 'GET /api/v1/usage/reconciliation'),
          tab('Cost calculator', 'usage/calculator', 'POST /api/v1/pricing/quote')
        ]
      }),
      item('Budgets', 'budgets', 'wallet', {
        tabs: [
          tab('Installation limit', 'budgets/limit', 'GET /api/v1/budgets/installation'),
          tab('Budget groups', 'budgets/groups', 'GET /api/v1/budget-groups'),
          tab('Increase requests', 'budgets/increases', 'GET /api/v1/budget-increases'),
          tab(SECTIONS.pendingAgentSpend, 'budgets/exposure', 'GET /api/v1/execution-debits')
        ]
      }),
      item('Pricing', 'pricing', 'tag', {
        tabs: [
          tab('Price lists', 'pricing/sources', 'GET /api/v1/pricing/sources'),
          tab('Discounts', 'pricing/discounts', 'GET /api/v1/pricing/discounts'),
          tab('Rate cards', 'pricing/rate-cards', 'GET /api/v1/rate-cards'),
          tab('Price changes', 'pricing/revisions', 'GET /api/v1/pricing/revisions')
        ]
      })
    ]
  },
  {
    id: 'access',
    label: 'Access',
    defaultExpanded: false,
    items: [
      item('API keys', 'keys', 'key', { route: 'GET /api/v1/api-keys' }),
      item('Projects', 'projects', 'folder', { route: 'GET /api/v1/project-memberships' }),
      item('Organizations', 'organizations', 'building', { route: 'GET /api/v1/organizations' }),
      item('Members', 'members', 'access', {
        tabs: [
          tab('People', 'members/people', 'GET /api/v1/users'),
          tab('Invitations', 'members/invitations', 'GET /api/v1/invitations'),
          tab('Sessions', 'members/sessions', 'GET /api/v1/sessions')
        ]
      }),
      item('Identity', 'identity', 'id', {
        tabs: [
          tab('Single sign-on', 'identity/sso', 'GET /api/v1/oidc/configuration'),
          tab('Directory sync', 'identity/scim', 'GET /api/v1/scim/groups'),
          tab('Workload identity', 'identity/workload', 'GET /api/v1/workload-issuers'),
          tab('Management tokens', 'identity/tokens', 'GET /api/v1/management-tokens')
        ]
      })
    ]
  },
  {
    id: 'agents-code',
    label: 'Agents & Code mode',
    defaultExpanded: true,
    optional: true,
    items: [
      item('Agents and tools', 'agents', 'agent', {
        tabs: [
          tab('Toolsets', 'agents/toolsets', 'GET /api/v1/toolsets'),
          tab('Agents', 'agents/definitions', 'GET /api/v1/agents'),
          tab('Prompts', 'agents/prompts', 'GET /api/v1/prompts')
        ]
      }),
      item('MCP servers', 'mcp-servers', 'server', { route: 'GET /api/v1/mcp-servers' }),
      item('Activity', 'activity', 'activity', {
        tabs: [
          tab('Runs', 'activity/runs', 'GET /api/v1/agent-runs'),
          tab('Tool calls', 'activity/tool-calls', 'GET /api/v1/mcp-tool-calls'),
          tab(SECTIONS.agentToAgentTasks, 'activity/tasks', 'GET /api/v1/a2a-tasks'),
          tab('Delegations', 'activity/delegations', 'GET /api/v1/agent-delegations')
        ]
      }),
      item('Investigations', 'investigations', 'search', { route: 'GET /api/v1/investigations' }),
      item('My connections', 'agents/grants', 'link', { route: 'GET /api/v1/mcp-user-grants' }),
      item('Code mode', 'code-mode', 'code', {
        tabs: [
          tab('Routes', 'code-mode', 'GET /api/v1/code/routes'),
          tab('Accounts', 'code-mode/accounts', 'GET /api/v1/code/accounts'),
          tab('Pools', 'code-mode/pools', 'GET /api/v1/code/pools'),
          tab('Budgets', 'code-mode/budgets', 'GET /api/v1/code/budgets'),
          tab('Activity', 'code-mode/activity', 'GET /api/v1/code/attempts')
        ]
      })
    ]
  }
];
