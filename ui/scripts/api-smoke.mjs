import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { transform } from 'esbuild';

const source = await readFile(new URL('../src/lib/api.ts', import.meta.url), 'utf8');
const { code } = await transform(source, { loader: 'ts', format: 'esm', target: 'es2022' });
const moduleUrl = `data:text/javascript;base64,${Buffer.from(code).toString('base64')}`;
const { IntervalisApi, ApiError } = await import(moduleUrl);

const requests = [];
globalThis.fetch = async (url, init = {}) => {
  requests.push({ url: String(url), init });
  if (String(url).endsWith('/workflow-versions/version-17/runs')) {
    return Response.json({ id: 'run-31', workflow_version_id: 'version-17', state: 'queued', tasks: [] }, { status: 202 });
  }
  if (String(url).endsWith('/workflow-runs/run-31')) {
    return Response.json({
      id: 'run-31', state: 'running',
      scheduled_at: '2026-12-05T12:00:00Z',
      data_interval_start: '2026-12-05T11:00:00Z',
      data_interval_end: '2026-12-05T12:00:00Z',
      tasks: [{ id: 'task-1', state: 'running' }]
    });
  }
  if (String(url).endsWith('/workflow-runs/run-31/tasks/task-1/retry')) {
    return Response.json({ attempt_id: 'attempt-2', state: 'queued', pinned_version_preserved: true }, { status: 202 });
  }
  if (String(url).endsWith('/workflow-runs/run-31/tasks/task-1/reconcile')) {
    return Response.json({ workflow_run_id: 'run-31', task_key: 'task-1', decision: JSON.parse(init.body).decision });
  }
  if (String(url).endsWith('/scripts/script-7/test')) {
    return Response.json({ id: 'run-test-1', state: 'queued' }, { status: 202 });
  }
  if (String(url).endsWith('/workflows/workflow-8/publish')) {
    return Response.json({ error: 'workflow validation failed', issues: [{ task_id: 'task-1', field: 'script_version_id', message: 'Version is not published' }] }, { status: 422 });
  }
  if (String(url).endsWith('/schedules/schedule-3/occurrences')) {
    return Response.json({ items: [{ id: 'occurrence-1', schedule_id: 'schedule-3', occurrence_at: '2026-12-05T12:00:00Z', state: 'queued', created_at: '2026-12-05T12:00:00Z' }] });
  }
  if (String(url).endsWith('/schedules/schedule-3/revisions?limit=50')) {
    return Response.json({ items: [{ revision: 2, actor_id: 'user-4', created_at: '2026-12-05T12:00:00Z', config: { name: 'Daily export' } }] });
  }
  if (String(url).endsWith('/schedules/schedule-3') && init.method === 'PUT') {
    return Response.json({ id: 'schedule-3', ...JSON.parse(init.body), enabled: true });
  }
  if (String(url).endsWith('/schedules/schedule-3/enabled')) {
    return Response.json({ id: 'schedule-3', enabled: JSON.parse(init.body).enabled });
  }
  if (String(url) === '/api/v1/schedules' && init.method === 'POST') {
    return Response.json({ id: 'schedule-3', ...JSON.parse(init.body), enabled: true }, { status: 201 });
  }
  if (String(url) === '/api/v1/schedules') {
    return Response.json({ items: [{ id: 'schedule-3', name: 'Daily export', kind: 'cron', enabled: true }] });
  }
  throw new Error(`Unexpected request: ${url}`);
};

const api = new IntervalisApi('/api/v1');
api.setSelectedWorkspace('workspace-9');

const created = await api.startWorkflowRun('version-17');
assert.equal(created.id, 'run-31');
assert.equal(requests[0].url, '/api/v1/workflow-versions/version-17/runs');
assert.equal(requests[0].init.method, 'POST');
assert.equal(requests[0].init.headers.get('X-Intervalis-Workspace-ID'), 'workspace-9');
assert.equal(requests[0].init.headers.get('Content-Type'), 'application/json');
assert.equal(requests[0].init.credentials, 'include');
assert.equal(requests[0].init.body, JSON.stringify({ input: {} }));

const detail = await api.getWorkflowRun('run-31');
assert.equal(detail.state, 'running');
assert.equal(detail.scheduled_at, '2026-12-05T12:00:00Z');
assert.equal(detail.data_interval_start, '2026-12-05T11:00:00Z');
assert.equal(detail.data_interval_end, '2026-12-05T12:00:00Z');
assert.equal(requests[1].url, '/api/v1/workflow-runs/run-31');
assert.equal(requests[1].init.method, undefined);

const retry = await api.retryWorkflowTask('run-31', 'task-1');
assert.equal(retry.pinned_version_preserved, true);
assert.equal(requests.at(-1).url, '/api/v1/workflow-runs/run-31/tasks/task-1/retry');
assert.equal(requests.at(-1).init.body, '{}');

const reconciliation = await api.reconcileWorkflowTask('run-31', 'task-1', {
  decision: 'succeeded', reason_code: 'external_state_verified', outputs: { count: 3 }
});
assert.equal(reconciliation.decision, 'succeeded');
assert.deepEqual(JSON.parse(requests.at(-1).init.body), {
  decision: 'succeeded', reason_code: 'external_state_verified', outputs: { count: 3 }
});

await assert.rejects(api.publishWorkflow('workflow-8'), (error) => {
  assert.ok(error instanceof ApiError);
  assert.equal(error.status, 422);
  assert.equal(error.issues[0].task_id, 'task-1');
  return true;
});

const schedules = await api.listSchedules();
assert.equal(schedules[0].id, 'schedule-3');
assert.equal(requests[5].url, '/api/v1/schedules');

const scheduleInput = {
  name: 'Daily export', workflow_version_id: 'workflow-version-4', kind: 'cron',
  cron_expression: '0 9 * * 1-5', timezone: 'Europe/Paris', starts_at: '2026-12-05T08:55:00.000Z',
  misfire_policy: 'catch_up', misfire_grace_seconds: 60, catchup_limit: 3,
  overlap_policy: 'forbid', max_concurrent: 1, inputs: { region: 'us-east' }
};
await api.createSchedule(scheduleInput);
assert.equal(requests[6].init.method, 'POST');
assert.deepEqual(JSON.parse(requests[6].init.body), scheduleInput);

const occurrences = await api.listScheduleOccurrences('schedule-3');
assert.equal(occurrences[0].state, 'queued');
assert.equal(requests[7].url, '/api/v1/schedules/schedule-3/occurrences');

const revisedSchedule = await api.updateSchedule('schedule-3', scheduleInput);
assert.equal(revisedSchedule.id, 'schedule-3');
assert.equal(requests.at(-1).url, '/api/v1/schedules/schedule-3');
assert.equal(requests.at(-1).init.method, 'PUT');
assert.deepEqual(JSON.parse(requests.at(-1).init.body), scheduleInput);

const revisions = await api.listScheduleRevisions('schedule-3');
assert.equal(revisions[0].revision, 2);
assert.equal(revisions[0].actor_id, 'user-4');
assert.equal(requests.at(-1).url, '/api/v1/schedules/schedule-3/revisions?limit=50');

const updatedSchedule = await api.setScheduleEnabled('schedule-3', false);
assert.equal(updatedSchedule.enabled, false);
assert.equal(requests.at(-1).init.method, 'POST');
assert.equal(requests.at(-1).init.body, JSON.stringify({ enabled: false }));

const draftTest = await api.testScriptDraft('script-7', { region: 'eu-west', dry_run: true });
assert.deepEqual(draftTest, { id: 'run-test-1', state: 'queued' });
assert.equal(requests.at(-1).url, '/api/v1/scripts/script-7/test');
assert.equal(requests.at(-1).init.method, 'POST');
assert.equal(requests.at(-1).init.headers.get('X-Intervalis-Workspace-ID'), 'workspace-9');
assert.deepEqual(JSON.parse(requests.at(-1).init.body), { inputs: { region: 'eu-west', dry_run: true } });

console.log('API adapter smoke passed: workspace-scoped draft testing, workflow/recovery, schedules, and validation routes.');
