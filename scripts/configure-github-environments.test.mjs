import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { chmodSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import test from 'node:test';

const repoRoot = resolve(import.meta.dirname, '..');
const scriptPath = join(repoRoot, 'scripts/configure-github-environments.sh');

const catalogDriftSecrets = [
  'OLP_LIVE_OPENAI_API_KEY',
  'OLP_LIVE_ANTHROPIC_API_KEY',
  'OLP_LIVE_GEMINI_API_KEY',
  'OLP_LIVE_MISTRAL_API_KEY',
  'OLP_LIVE_GROQ_API_KEY',
  'OLP_LIVE_XAI_API_KEY',
  'OLP_LIVE_DEEPSEEK_API_KEY',
  'OLP_LIVE_CEREBRAS_API_KEY',
  'OLP_LIVE_MOONSHOT_API_KEY'
];

function createCompliantState() {
  return {
    defaultRepo: 'tyk-swe/olp',
    repoSecrets: ['UNRELATED_SECRET'],
    repoVariables: ['UNRELATED_VAR'],
    environments: {
      copilot: { reviewers: [], deployment_branch_policy: null, policies: [], secrets: [], variables: [] },
      'live-providers': { reviewers: [], deployment_branch_policy: null, policies: [], secrets: [], variables: [] },
      release: {
        reviewers: [],
        deployment_branch_policy: { protected_branches: false, custom_branch_policies: true },
        policies: [{ id: 101, name: 'v0.*', type: 'tag' }],
        secrets: ['OLP_SIGNING_KEY'],
        variables: ['OLP_SIGNING_KEY_ID']
      },
      'catalog-drift': {
        reviewers: [],
        deployment_branch_policy: { protected_branches: false, custom_branch_policies: true },
        policies: [{ id: 201, name: 'main', type: 'branch' }],
        secrets: [...catalogDriftSecrets],
        variables: []
      }
    },
    workflowRuns: [],
    calls: [],
    nextPolicyId: 500
  };
}

const mockGhSource = `#!/usr/bin/env node
const { execFileSync } = require('node:child_process');
const { readFileSync, writeFileSync } = require('node:fs');

const statePath = process.env.MOCK_GH_STATE;
const state = JSON.parse(readFileSync(statePath, 'utf8'));
const args = process.argv.slice(2);

function save() {
  writeFileSync(statePath, JSON.stringify(state, null, 2));
}

function outputJson(obj, jqExpr) {
  const json = JSON.stringify(obj);
  if (!jqExpr) {
    process.stdout.write(json + '\\n');
    return;
  }
  const out = execFileSync('jq', ['-r', jqExpr], { input: json, encoding: 'utf8' });
  process.stdout.write(out);
}

if (args[0] === 'repo' && args[1] === 'view') {
  let jqExpr = null;
  for (let i = 2; i < args.length; i++) {
    if (args[i] === '--jq') jqExpr = args[++i];
  }
  state.calls.push({ cmd: 'repo view' });
  save();
  outputJson({ nameWithOwner: state.defaultRepo }, jqExpr);
  process.exit(0);
}

if (args[0] === 'api') {
  let method = 'GET';
  let jqExpr = null;
  let hasInput = false;
  let endpoint = null;
  for (let i = 1; i < args.length; i++) {
    const a = args[i];
    if (a === '--method' || a === '-X') {
      method = args[++i];
    } else if (a === '--jq') {
      jqExpr = args[++i];
    } else if (a === '--paginate') {
      // handled transparently
    } else if (a === '-H') {
      i++;
    } else if (a === '--input') {
      i++;
      hasInput = true;
    } else if (!endpoint) {
      endpoint = a;
    }
  }
  const stdinText = hasInput ? readFileSync(0, 'utf8').trim() : '';
  const body = stdinText ? JSON.parse(stdinText) : null;
  state.calls.push({ method, endpoint, body });

  const envMatch = endpoint.match(/^repos\\/([^/]+\\/[^/]+)\\/environments\\/([^/]+)$/);
  if (envMatch) {
    const envName = envMatch[2];
    if (method === 'GET') {
      const env = state.environments[envName];
      if (!env) {
        save();
        process.stderr.write('gh: Not Found (HTTP 404)\\n');
        process.exit(1);
      }
      const protectionRules = [];
      if (env.reviewers && env.reviewers.length > 0) {
        protectionRules.push({ type: 'required_reviewers', reviewers: env.reviewers });
      }
      save();
      outputJson(
        {
          name: envName,
          protection_rules: protectionRules,
          deployment_branch_policy: env.deployment_branch_policy
        },
        jqExpr
      );
      process.exit(0);
    }
    if (method === 'PUT') {
      const existing = state.environments[envName] || {
        reviewers: [],
        deployment_branch_policy: null,
        policies: [],
        secrets: [],
        variables: []
      };
      if (Object.prototype.hasOwnProperty.call(body, 'reviewers')) {
        existing.reviewers = body.reviewers;
      }
      if (Object.prototype.hasOwnProperty.call(body, 'deployment_branch_policy')) {
        existing.deployment_branch_policy = body.deployment_branch_policy;
      }
      state.environments[envName] = existing;
      save();
      outputJson({ name: envName }, jqExpr);
      process.exit(0);
    }
  }

  const policiesMatch = endpoint.match(
    /^repos\\/([^/]+\\/[^/]+)\\/environments\\/([^/]+)\\/deployment-branch-policies(?:\\/(\\d+))?$/
  );
  if (policiesMatch) {
    const envName = policiesMatch[2];
    const policyId = policiesMatch[3] ? Number(policiesMatch[3]) : null;
    const env = state.environments[envName];
    if (!env || !env.deployment_branch_policy || !env.deployment_branch_policy.custom_branch_policies) {
      save();
      process.stderr.write('gh: Not Found (HTTP 404)\\n');
      process.exit(1);
    }
    if (method === 'GET') {
      save();
      outputJson({ total_count: env.policies.length, branch_policies: env.policies }, jqExpr);
      process.exit(0);
    }
    if (method === 'POST') {
      const dup = env.policies.find((p) => p.name === body.name && (p.type || 'branch') === (body.type || 'branch'));
      if (dup) {
        save();
        process.stderr.write('gh: Validation Failed (HTTP 422)\\n');
        process.exit(1);
      }
      const created = { id: state.nextPolicyId++, name: body.name, type: body.type || 'branch' };
      env.policies.push(created);
      save();
      outputJson(created, jqExpr);
      process.exit(0);
    }
    if (method === 'DELETE') {
      env.policies = env.policies.filter((p) => p.id !== policyId);
      save();
      process.exit(0);
    }
  }

  const envSecretsMatch = endpoint.match(/^repos\\/([^/]+\\/[^/]+)\\/environments\\/([^/]+)\\/secrets$/);
  if (envSecretsMatch && method === 'GET') {
    const env = state.environments[envSecretsMatch[2]];
    save();
    outputJson({ total_count: env.secrets.length, secrets: env.secrets.map((name) => ({ name })) }, jqExpr);
    process.exit(0);
  }

  const envVarsMatch = endpoint.match(/^repos\\/([^/]+\\/[^/]+)\\/environments\\/([^/]+)\\/variables$/);
  if (envVarsMatch && method === 'GET') {
    const env = state.environments[envVarsMatch[2]];
    save();
    outputJson({ total_count: env.variables.length, variables: env.variables.map((name) => ({ name })) }, jqExpr);
    process.exit(0);
  }

  if (/^repos\\/[^/]+\\/[^/]+\\/actions\\/secrets$/.test(endpoint) && method === 'GET') {
    save();
    outputJson(
      { total_count: state.repoSecrets.length, secrets: state.repoSecrets.map((name) => ({ name })) },
      jqExpr
    );
    process.exit(0);
  }

  if (/^repos\\/[^/]+\\/[^/]+\\/actions\\/variables$/.test(endpoint) && method === 'GET') {
    save();
    outputJson(
      { total_count: state.repoVariables.length, variables: state.repoVariables.map((name) => ({ name })) },
      jqExpr
    );
    process.exit(0);
  }

  const runsMatch = endpoint.match(
    /^repos\\/[^/]+\\/[^/]+\\/actions\\/workflows\\/catalog-drift\\.yml\\/runs\\?status=(waiting|queued)&per_page=100$/
  );
  if (runsMatch && method === 'GET') {
    const status = runsMatch[1];
    const matching = state.workflowRuns.filter((r) => r.status === status);
    save();
    outputJson({ total_count: matching.length, workflow_runs: matching }, jqExpr);
    process.exit(0);
  }

  const cancelMatch = endpoint.match(/^repos\\/[^/]+\\/[^/]+\\/actions\\/runs\\/(\\d+)\\/cancel$/);
  if (cancelMatch && method === 'POST') {
    const runId = Number(cancelMatch[1]);
    for (const run of state.workflowRuns) {
      if (run.id === runId) run.status = 'cancelled';
    }
    save();
    process.exit(0);
  }

  save();
  process.stderr.write('unexpected gh api call: ' + method + ' ' + endpoint + '\\n');
  process.exit(1);
}

process.stderr.write('unexpected gh args: ' + args.join(' ') + '\\n');
process.exit(1);
`;

function runScript(args, state) {
  const dir = mkdtempSync(join(tmpdir(), 'olp-gh-env-test-'));
  try {
    const statePath = join(dir, 'state.json');
    const ghPath = join(dir, 'gh');
    writeFileSync(statePath, JSON.stringify(state, null, 2));
    writeFileSync(ghPath, mockGhSource);
    chmodSync(ghPath, 0o755);

    const env = { ...process.env, MOCK_GH_STATE: statePath, PATH: `${dir}:${process.env.PATH}` };

    try {
      const stdout = execFileSync(scriptPath, args, { env, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
      return { exitCode: 0, stdout, stderr: '', state: JSON.parse(readFileSync(statePath, 'utf8')) };
    } catch (error) {
      return {
        exitCode: error.status ?? 1,
        stdout: error.stdout?.toString() ?? '',
        stderr: error.stderr?.toString() ?? '',
        state: JSON.parse(readFileSync(statePath, 'utf8'))
      };
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

test('CLI argument validation rejects invalid flag combinations', () => {
  const state = createCompliantState();

  const both = runScript(['--check', '--apply'], state);
  assert.equal(both.exitCode, 2);
  assert.match(both.stderr, /cannot combine --check and --apply/);

  const staleWithoutApply = runScript(['--check', '--cancel-stale-runs'], state);
  assert.equal(staleWithoutApply.exitCode, 2);
  assert.match(staleWithoutApply.stderr, /--cancel-stale-runs requires --apply/);

  const badRepo = runScript(['--repo', 'not-a-repo'], state);
  assert.equal(badRepo.exitCode, 2);
  assert.match(badRepo.stderr, /owner\/name format/);

  const help = runScript(['--help'], state);
  assert.equal(help.exitCode, 0);
  assert.match(help.stdout, /Usage: configure-github-environments\.sh/);
});

test('--check defaults to active gh repo and exits 0 when compliant', () => {
  const result = runScript([], createCompliantState());
  assert.equal(result.exitCode, 0, result.stdout + result.stderr);
  assert.match(result.stdout, /all GitHub environment checks passed for tyk-swe\/olp/);
  assert.ok(result.state.calls.some((c) => c.cmd === 'repo view'));
  assert.equal(
    result.state.calls.filter((c) => c.method && c.method !== 'GET').length,
    0,
    '--check must never perform mutating API calls'
  );
});

test('--check reports missing environments, duplicates, reviewers, missing secrets, and stale runs', () => {
  const state = createCompliantState();
  state.repoSecrets.push('OLP_SIGNING_KEY');
  state.repoVariables.push('OLP_SIGNING_KEY_ID');
  state.environments.release.policies = [{ id: 101, name: 'main', type: 'branch' }];
  state.environments.release.secrets = [];
  state.environments.release.variables = [];
  state.environments['catalog-drift'].reviewers = [{ id: 1, type: 'User' }];
  state.environments['catalog-drift'].secrets = state.environments['catalog-drift'].secrets.slice(0, 7);
  state.workflowRuns = [
    { id: 50830462399, status: 'waiting', created_at: '2026-12-21T06:17:00Z' },
    { id: 49439170578, status: 'queued', created_at: '2026-12-14T06:17:00Z' }
  ];

  const result = runScript(['--check', '--repo', 'tyk-swe/olp'], state);
  assert.equal(result.exitCode, 1);
  assert.match(result.stdout, /FAIL \[release\]: expected deployment policy \[tag:v0\.\*\] only/);
  assert.match(result.stdout, /FAIL \[release\]: missing environment secret OLP_SIGNING_KEY/);
  assert.match(result.stdout, /FAIL \[release\]: missing environment variable OLP_SIGNING_KEY_ID/);
  assert.match(result.stdout, /gh secret delete OLP_SIGNING_KEY --repo tyk-swe\/olp/);
  assert.match(result.stdout, /gh variable delete OLP_SIGNING_KEY_ID --repo tyk-swe\/olp/);
  assert.match(result.stdout, /FAIL \[catalog-drift\]: expected 0 required reviewers, got 1/);
  assert.match(result.stdout, /FAIL \[catalog-drift\]: missing environment secret OLP_LIVE_CEREBRAS_API_KEY/);
  assert.match(result.stdout, /FAIL \[catalog-drift\]: missing environment secret OLP_LIVE_MOONSHOT_API_KEY/);
  assert.match(result.stdout, /stale catalog-drift\.yml run 50830462399 is still waiting/);
  assert.match(result.stdout, /stale catalog-drift\.yml run 49439170578 is still queued/);
});

test('--apply provisions missing environments, reconciles policies, cancels stale runs, and is idempotent', () => {
  const state = createCompliantState();
  delete state.environments.release;
  state.environments['catalog-drift'] = {
    reviewers: [{ id: 42, type: 'User' }],
    deployment_branch_policy: { protected_branches: false, custom_branch_policies: true },
    policies: [
      { id: 201, name: 'main', type: 'branch' },
      { id: 202, name: 'develop', type: 'branch' }
    ],
    secrets: [...catalogDriftSecrets],
    variables: []
  };
  state.workflowRuns = [
    { id: 50830462399, status: 'waiting', created_at: '2026-12-21T06:17:00Z' },
    { id: 49439170578, status: 'queued', created_at: '2026-12-14T06:17:00Z' }
  ];

  const first = runScript(['--apply', '--cancel-stale-runs', '--repo', 'tyk-swe/olp'], state);
  assert.equal(first.exitCode, 0, first.stdout + first.stderr);
  assert.deepEqual(first.state.environments.release.deployment_branch_policy, {
    protected_branches: false,
    custom_branch_policies: true
  });
  assert.deepEqual(
    first.state.environments.release.policies.map(({ name, type }) => ({ name, type })),
    [{ name: 'v0.*', type: 'tag' }]
  );
  assert.deepEqual(first.state.environments['catalog-drift'].reviewers, []);
  assert.deepEqual(
    first.state.environments['catalog-drift'].policies.map(({ name, type }) => ({ name, type })),
    [{ name: 'main', type: 'branch' }]
  );
  assert.deepEqual(
    first.state.workflowRuns.map((r) => r.status),
    ['cancelled', 'cancelled']
  );
  // Existing unrelated environments must remain untouched.
  assert.ok(first.state.environments.copilot);
  assert.ok(first.state.environments['live-providers']);
  assert.equal(
    first.state.calls.some((c) => /environments\/(copilot|live-providers)/.test(c.endpoint ?? '')),
    false
  );

  // Set the release secrets/variables and re-run --apply to verify idempotency.
  first.state.environments.release.secrets = ['OLP_SIGNING_KEY'];
  first.state.environments.release.variables = ['OLP_SIGNING_KEY_ID'];
  first.state.calls = [];

  const second = runScript(['--apply', '--cancel-stale-runs', '--repo', 'tyk-swe/olp'], first.state);
  assert.equal(second.exitCode, 0, second.stdout + second.stderr);
  assert.match(second.stdout, /all GitHub environment checks passed for tyk-swe\/olp/);
  assert.equal(
    second.state.calls.filter((c) => c.method === 'POST' || c.method === 'DELETE').length,
    0,
    'repeated --apply must not re-create or delete policies or cancel already-cancelled runs'
  );

  const check = runScript(['--check', '--repo', 'tyk-swe/olp'], second.state);
  assert.equal(check.exitCode, 0, check.stdout + check.stderr);
});
