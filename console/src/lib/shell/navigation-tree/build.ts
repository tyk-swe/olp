import type { NavigationSection } from './types.js';
import { item, tab } from './helpers.js';

export const BUILD_SECTION: NavigationSection = {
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
};
