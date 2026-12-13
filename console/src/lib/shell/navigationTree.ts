import { resolve } from '$app/paths';
import type { Path } from '$app/types';
import type { IconName } from '#lib/components/icons.js';
import type { TabLink } from '#lib/components/tabLinks.js';
import type { ManagementRoute } from '#lib/management/requirements.js';

export type NavigationLeaf = TabLink & { readonly route?: ManagementRoute };

export type NavigationItem = NavigationLeaf & {
  readonly icon: IconName;
  readonly description?: string;
  readonly tabs?: readonly NavigationLeaf[];
};

export type NavigationSection = { readonly label: string; readonly items: readonly NavigationItem[] };

type ItemOptions = { readonly route?: ManagementRoute; readonly tabs?: readonly NavigationLeaf[] };

export const tab = (label: string, path: Path, route?: ManagementRoute): NavigationLeaf => ({
  label,
  href: resolve(path),
  ...(route ? { route } : {})
});

const item = (
  label: string,
  path: Path,
  icon: IconName,
  description?: string,
  { route, tabs }: ItemOptions = {}
): NavigationItem => ({
  label,
  href: resolve(path),
  icon,
  ...(description ? { description } : {}),
  ...(route ? { route } : {}),
  ...(tabs ? { tabs } : {})
});

export const OVERVIEW: NavigationItem = item('Overview', '', 'overview');

export const PLAYGROUND: NavigationItem = item('Playground', 'playground', 'playground', undefined, {
  route: 'POST /api/v1/playground'
});

export const SETTINGS: NavigationItem = item(
  'Settings',
  'settings',
  'settings',
  'Installation-wide defaults that apply to every project',
  {
    tabs: [
      tab('General', 'settings/general', 'GET /api/v1/settings'),
      tab('Sign-in & security', 'settings/security', 'GET /api/v1/settings'),
      tab('Data retention', 'settings/retention', 'GET /api/v1/settings'),
      tab('Default routing', 'settings/routing', 'GET /api/v1/settings'),
      tab('Import & export', 'settings/configuration', 'GET /api/v1/configuration/export')
    ]
  }
);

export const PROFILE: NavigationItem = item('Your profile', 'settings/profile', 'access');

export const NAVIGATION_SECTIONS: readonly NavigationSection[] = [
  {
    label: 'Build',
    items: [
      item('Providers', 'providers', 'provider', 'Upstream model vendors and the credentials used to reach them', {
        route: 'GET /api/v1/providers'
      }),
      item('Models', 'models', 'model', 'Models your providers offer, and the catalog you publish to callers', {
        tabs: [
          tab('Provider models', 'models', 'GET /api/v1/provider-models'),
          tab('Published catalog', 'models/catalog', 'GET /api/v1/catalog')
        ]
      }),
      item('Routes', 'routes', 'route', 'Model names callers use, and where each request is sent', {
        tabs: [
          tab('Routes', 'routes', 'GET /api/v1/routes'),
          tab('Templates', 'routes/templates', 'GET /api/v1/route-templates')
        ]
      }),
      item('Guardrails', 'guardrails', 'guardrail', 'Checks that run on prompts and responses', {
        tabs: [
          tab('Checks', 'guardrails/checks', 'GET /api/v1/guardrails'),
          tab('Policies', 'guardrails/policies', 'GET /api/v1/guardrail-policies'),
          tab('Where they apply', 'guardrails/attachments', 'GET /api/v1/guardrail-attachments'),
          tab('Credentials', 'guardrails/credentials', 'GET /api/v1/guardrail-credentials'),
          tab('Preview', 'guardrails/preview', 'GET /api/v1/guardrails/preview'),
          tab('Try it', 'guardrails/try', 'POST /api/v1/guardrails/evaluate')
        ]
      }),
      item(
        'Code mode',
        'code-mode',
        'code',
        'Connect coding assistants like Codex, Claude Code, and OpenCode to subscription accounts or metered targets',
        {
          tabs: [
            tab('Routes', 'code-mode', 'GET /api/v1/code/routes'),
            tab('Accounts', 'code-mode/accounts', 'GET /api/v1/code/accounts'),
            tab('Pools', 'code-mode/pools', 'GET /api/v1/code/pools'),
            tab('Budgets', 'code-mode/budgets', 'GET /api/v1/code/budgets'),
            tab('Activity', 'code-mode/activity', 'GET /api/v1/code/attempts')
          ]
        }
      ),
      item('Plugins', 'plugins', 'plugin', 'Extensions that add providers, guardrails and tools', {
        route: 'GET /api/v1/plugins'
      })
    ]
  },
  {
    label: 'Agents',
    items: [
      item('Agents and tools', 'agents', 'agent', 'Toolsets, agents and prompts you publish to callers', {
        tabs: [
          tab('Toolsets', 'agents/toolsets', 'GET /api/v1/toolsets'),
          tab('Agents', 'agents/definitions', 'GET /api/v1/agents'),
          tab('Prompts', 'agents/prompts', 'GET /api/v1/prompts')
        ]
      }),
      item('MCP servers', 'mcp-servers', 'server', 'Tool servers your agents and toolsets can call', {
        route: 'GET /api/v1/mcp-servers'
      }),
      item('Activity', 'activity', 'activity', 'What agents and tools did, and on whose behalf', {
        tabs: [
          tab('Runs', 'activity/runs', 'GET /api/v1/agent-runs'),
          tab('Tool calls', 'activity/tool-calls', 'GET /api/v1/mcp-tool-calls'),
          tab('Agent-to-agent tasks', 'activity/tasks', 'GET /api/v1/a2a-tasks'),
          tab('Delegations', 'activity/delegations', 'GET /api/v1/agent-delegations')
        ]
      }),
      item('Investigations', 'investigations', 'search', 'Ask an agent to explain what happened in a time window', {
        route: 'GET /api/v1/investigations'
      }),
      item('My connections', 'agents/grants', 'link', 'Tool accounts you have connected for agents to act as you', {
        route: 'GET /api/v1/mcp-user-grants'
      })
    ]
  },
  {
    label: 'Access',
    items: [
      item('API keys', 'keys', 'key', 'Keys that applications use to call the gateway', {
        route: 'GET /api/v1/api-keys'
      }),
      item('Projects', 'projects', 'folder', 'Groups of keys, routes and budgets owned by one team', {
        route: 'GET /api/v1/project-memberships'
      }),
      item('Organizations', 'organizations', 'building', 'The top level that projects belong to', {
        route: 'GET /api/v1/organizations'
      }),
      item('Members', 'members', 'access', 'People who can sign in to this console', {
        tabs: [
          tab('People', 'members/people', 'GET /api/v1/users'),
          tab('Invitations', 'members/invitations', 'GET /api/v1/invitations'),
          tab('Sessions', 'members/sessions', 'GET /api/v1/sessions')
        ]
      }),
      item('Identity', 'identity', 'id', 'Single sign-on, directory sync and machine identities', {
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
    label: 'Spend',
    items: [
      item('Usage', 'usage', 'usage', 'Tokens, requests and cost across your traffic', {
        tabs: [
          tab('Summary', 'usage', 'GET /api/v1/usage/summary'),
          tab('Routing savings', 'usage/routing', 'GET /api/v1/usage/selector-savings'),
          tab('Reconciliation', 'usage/reconciliation', 'GET /api/v1/usage/reconciliation'),
          tab('Cost calculator', 'usage/calculator', 'POST /api/v1/pricing/quote')
        ]
      }),
      item('Budgets', 'budgets', 'wallet', 'Spending limits and requests to raise them', {
        tabs: [
          tab('Installation limit', 'budgets/limit', 'GET /api/v1/budgets/installation'),
          tab('Budget groups', 'budgets/groups', 'GET /api/v1/budget-groups'),
          tab('Increase requests', 'budgets/increases', 'GET /api/v1/budget-increases'),
          tab('Pending agent spend', 'budgets/exposure', 'GET /api/v1/execution-debits')
        ]
      }),
      item('Pricing', 'pricing', 'tag', 'How request costs are calculated', {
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
    label: 'Observe',
    items: [
      item('Requests', 'requests', 'request', 'Every request the gateway handled', { route: 'GET /api/v1/requests' }),
      item('Media jobs', 'media-jobs', 'media', 'Long-running image, video and batch jobs', {
        route: 'GET /api/v1/media-jobs'
      }),
      item(
        'Provider resources',
        'provider-resources',
        'box',
        'Files, vector stores and other objects created at providers',
        { route: 'GET /api/v1/provider-resources' }
      ),
      item('Notifications', 'notifications', 'bell', 'Alerts sent when budgets or keys need attention', {
        tabs: [
          tab('Destinations', 'notifications/destinations', 'GET /api/v1/notifications/destinations'),
          tab('Rules', 'notifications/rules', 'GET /api/v1/notifications/rules'),
          tab('Delivery log', 'notifications/deliveries', 'GET /api/v1/notifications/deliveries')
        ]
      }),
      item('Exports', 'exports', 'export', 'Send logs, traces and signed usage records to other systems', {
        tabs: [
          tab('Telemetry', 'exports/telemetry', 'GET /api/v1/observability/sinks'),
          tab('Prompt capture', 'exports/capture', 'GET /api/v1/observability/capture-policies'),
          tab('Signed usage records', 'exports/signed', 'GET /api/v1/sinks')
        ]
      }),
      item('Health', 'health', 'health', 'Whether the gateway and its providers are working', {
        route: 'GET /api/v1/health/ready'
      }),
      item('Audit log', 'audit', 'audit', 'Who changed what, and when', { route: 'GET /api/v1/audit' })
    ]
  }
];
