import type { NavigationSection } from './types.js';
import { item, tab } from './helpers.js';

export const AGENTS_SECTION: NavigationSection = {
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
};
