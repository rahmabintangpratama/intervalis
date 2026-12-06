export type RunState =
  | 'queued'
  | 'starting'
  | 'running'
  | 'succeeded'
  | 'failed'
  | 'cancel_requested'
  | 'cancelled'
  | 'unknown'
  | string;

export interface EffectiveTaskLimits {
  memory_bytes: number;
  cpu_cores: number;
  pid_limit: number;
  tmpfs_bytes: number;
}

export interface ObservedResourceUsage {
  peak_cpu_millicores: number;
  peak_memory_bytes: number;
  samples: number;
}

export interface RunRecord {
  id: string;
  state: RunState;
  timeout_seconds: number;
  image?: string;
  created_at?: string;
  started_at?: string;
  completed_at?: string;
  finished_at?: string;
  updated_at?: string;
  exit_code?: number | null;
  logs?: string | string[];
  output?: unknown;
  error?: string;
  effective_limits?: EffectiveTaskLimits;
  observed_usage?: ObservedResourceUsage;
}

export interface CreateRunInput {
  image: string;
  script: string;
  timeout_seconds: number;
  unlimited_duration?: boolean;
}

export interface RunPage {
  items: RunRecord[];
  nextCursor: string | null;
}
export interface ArtifactRecord {
  id: string; attempt_id: string; filename: string; media_type: string;
  size_bytes: number; sha256: string; created_at: string;
}

export interface AuthStatus { setup_required: boolean }
export interface SessionUser { id: string; email: string; role: 'admin' | 'operator' | 'viewer' | string }
export interface WorkspaceRecord { id: string; name: string; role: 'owner' | 'editor' | 'viewer' | string; is_default?: boolean }
export interface WorkspaceMemberRecord { user_id: string; email: string; role: 'owner' | 'editor' | 'viewer' | string; created_at: string }
export interface WorkspaceConnectionRecord {
  id: string; workspace_id: string; name: string; description: string; enabled: boolean; created_at: string; updated_at: string;
}
export interface WorkspaceSecretRecord {
  id: string; connection_id: string; name: string; current_version: number; enabled: boolean; created_at: string; updated_at: string;
}
export interface ManagedUser { id: string; email: string; role: 'admin' | 'operator' | 'viewer'; is_active: boolean; created_at: string; updated_at: string }
export interface AuditEvent { id: string; workspace_id?: string; actor_user_id?: string; actor_email?: string; action: string; target_type: string; target_id: string; details: Record<string, unknown>; created_at: string }
export interface RetentionPolicy { execution_history_days: number; artifact_days: number; updated_by?: string; updated_at: string }
export interface RetentionPreview {
  as_of: string; execution_history_before: string; artifact_before: string;
  terminal_attempts: number; terminal_workflow_runs: number; terminal_workflow_tasks: number;
  scheduled_occurrences: number; artifacts: number; artifact_bytes: number;
}

export interface UsageReport {
  as_of: string;
  window: '24h' | '7d' | '30d';
  attempts: {
    total: number;
    queued: number;
    running: number;
    cancel_requested: number;
    succeeded: number;
    failed: number;
    timed_out: number;
    cancelled: number;
    unknown: number;
  };
  completed: { count: number; execution_seconds: number };
  artifacts: { count: number; bytes: number };
}
export interface RunnerResourceStatus {
  runner_id: string; profile: string; telemetry: string; storage_telemetry: 'available' | 'unavailable' | 'invalid'; wait_reason: string;
  effective_memory_free_bytes: number; effective_cpu_cores: number;
  docker_root_free_bytes: number; minimum_docker_free_bytes: number; updated_at: string;
}
export interface RegisteredRunner {
  id: string; name: string; enabled: boolean; created_at: string; updated_at: string;
  last_seen_at?: string; revoked_at?: string; resource_status?: RunnerResourceStatus; status_stale: boolean;
}
export interface RunnerRegistry { items: RegisteredRunner[]; bootstrap_runner_id: string }
export interface RuntimeProfileVersion {
  id: string; profile_id: string; version: number; runtime: string; image: string; source_filename: string; executable: string; arguments: string[]; contract_version: string; created_at: string;
}
export interface RuntimeProfileRecord {
  id: string; name: string; active: boolean; current_version: RuntimeProfileVersion;
  versions: RuntimeProfileVersion[]; created_at: string; updated_at: string;
}
export interface ResourceStatus {
  execution_enabled: boolean;
  available: boolean;
  stale?: boolean;
  runner_id?: string;
  profile?: 'development' | 'dedicated' | 'shared' | string;
  telemetry: 'healthy' | 'degraded' | 'unavailable' | 'invalid' | 'stale' | string;
  storage_telemetry?: 'available' | 'unavailable' | 'invalid' | string;
  wait_reason?: string;
  effective_memory_free_bytes?: number;
  effective_cpu_cores?: number;
  docker_root_free_bytes?: number;
  minimum_docker_free_bytes?: number;
  updated_at?: string;
}
export interface ResourcePolicy {
  execution_enabled: boolean; editable: boolean; policy_version: string;
  policy: {
    memory_headroom_bytes: number; memory_headroom_fraction: number; cpu_headroom_cores: number;
    default_attempt_memory_bytes: number; default_attempt_cpu_cores: number;
    max_attempt_memory_bytes: number; max_attempt_cpu_cores: number;
    max_aggregate_memory_bytes: number; max_aggregate_cpu_cores: number; max_concurrent_tasks: number;
    max_host_load_per_cpu: number; max_memory_psi_some_avg10: number; max_memory_psi_full_avg10: number;
    max_cpu_psi_some_avg10: number; max_io_psi_some_avg10: number;
    require_host_memory_pressure: boolean; require_host_cpu_pressure: boolean; require_host_io_pressure: boolean;
  };
}

export interface ScriptVersion {
  id: string; script_id: string; version: number; runtime: string; image: string;
  runtime_profile_version_id?: string;
  source: string; source_sha256: string; parameters: unknown; outputs: unknown;
  created_at: string; published_at?: string | null;
}
export interface ScriptRecord {
  id: string; name: string; description: string; created_at: string; updated_at: string;
  versions?: ScriptVersion[];
}
export interface ScriptInput {
  name: string; description: string; runtime: string; image: string; source: string;
  runtime_profile_version_id?: string;
  parameters: unknown; outputs: unknown;
}
export interface WorkflowTaskCondition {
  ref: { scope: 'task'; task: string; path: string };
  operator: 'equals' | 'not_equals' | 'exists';
  value?: unknown;
}
export interface WorkflowTask {
  id: string; name: string; script_version_id: string; depends_on?: string[];
  inputs?: Record<string, unknown>;
  secrets?: Record<string, { connection_id: string; secret_name: string }>;
  condition?: WorkflowTaskCondition;
}
export interface WorkflowDefinition { tasks: WorkflowTask[] }
export interface WorkflowVersion {
  id: string; workflow_id: string; version: number; definition: WorkflowDefinition;
  created_at: string; published_at?: string | null;
}
export interface WorkflowRecord {
  id: string; name: string; description: string; created_at: string; updated_at: string;
  version?: number | null; published_version?: number | null; task_count?: number;
  last_run_at?: string | null; last_run_state?: string | null; next_run_at?: string | null;
  versions?: WorkflowVersion[];
}
export interface WorkflowTaskRun {
  id: string; execution_attempt_id?: string; workflow_run_id: string; task_key: string; task_name?: string; script_version_id: string;
  depends_on: string[]; input_snapshot: unknown; input_mapping?: unknown; output_snapshot?: unknown; timeout_seconds: number; state: string;
  created_at: string; started_at?: string | null; finished_at?: string | null;
  exit_code?: number | null; logs: string; error?: string;
  effective_limits?: EffectiveTaskLimits;
  observed_usage?: ObservedResourceUsage;
}
export interface WorkflowRunRecord {
  id: string; workflow_id: string; workflow_version_id: string; rerun_of_id?: string; state: string; input_snapshot: unknown;
  created_at: string; started_at?: string | null; finished_at?: string | null;
  scheduled_at: string | null; data_interval_start: string | null; data_interval_end: string | null;
  error?: string; tasks?: WorkflowTaskRun[];
}
export interface WorkflowRunHistoryRecord {
  id: string; workflow_id: string; workflow_name: string; workflow_version_id: string; state: RunState;
  created_at: string; started_at?: string | null; finished_at?: string | null; scheduled_at?: string | null;
  data_interval_start?: string | null; data_interval_end?: string | null; rerun_of_id?: string | null;
}
export interface WorkflowRunHistoryPage {
  items: WorkflowRunHistoryRecord[];
  nextCursor: string | null;
}
export interface WorkflowTaskRetryResult { attempt_id: string; state: string; pinned_version_preserved: boolean }
export interface WorkflowTaskReconciliationInput {
  decision: 'succeeded' | 'failed';
  reason_code: 'external_state_verified' | 'no_external_effects' | 'compensation_completed';
  outputs?: Record<string, unknown>;
}
export interface ValidationIssue { task_id?: string; field: string; message: string }

export interface ScheduleRecord {
  id: string; name: string; workflow_version_id: string; kind: 'cron' | 'interval' | 'once' | string;
  inputs?: Record<string, unknown>;
  excluded_dates: string[];
  cron_expression?: string; interval_seconds?: number | null; timezone: string; starts_at: string;
  once_at?: string | null; misfire_policy: 'catch_up' | 'skip' | string; misfire_grace_seconds: number;
  catchup_limit: number; overlap_policy: 'forbid' | 'allow' | string; max_concurrent: number;
  next_run_at?: string | null; enabled: boolean; created_at: string; updated_at: string;
}
export interface ScheduleInput {
  name: string; workflow_version_id: string; kind: 'cron' | 'interval' | 'once';
  inputs?: Record<string, unknown>;
  excluded_dates: string[];
  cron_expression?: string; interval_seconds?: number; timezone: string; starts_at: string;
  once_at?: string; misfire_policy: 'catch_up' | 'skip'; misfire_grace_seconds: number;
  catchup_limit: number; overlap_policy: 'forbid' | 'allow'; max_concurrent: number;
}
export interface ScheduleRevision {
  revision: number;
  actor_id?: string | null;
  created_at: string;
  config: ScheduleInput;
}
export interface SchedulePreviewInput {
  kind: 'cron' | 'interval' | 'once';
  cron_expression?: string;
  interval_seconds?: number;
  timezone: string;
  starts_at: string;
  once_at?: string;
  count?: number;
  excluded_dates?: string[];
}
export interface SchedulePreviewItem {
  occurrence_at: string;
  excluded: boolean;
  reason?: 'calendar_exception';
}
export interface ScheduledOccurrence {
  id: string; schedule_id: string; occurrence_at: string; state: string;
  workflow_run_id?: string | null; reason?: string; created_at: string;
}
export interface BackfillResult { schedule_id: string; from: string; through: string; queued: number; skipped_overlap: number; skipped_calendar: number; already_recorded: number }

export class ApiError extends Error {
  status: number;
  issues: ValidationIssue[] = [];
  constructor(message: string, status = 0, issues: ValidationIssue[] = []) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.issues = issues;
  }
}

export class IntervalisApi {
  private selectedWorkspaceID: string | null = null;

  constructor(private base = '/api/v1') {
    if (typeof localStorage !== 'undefined') {
      this.selectedWorkspaceID = localStorage.getItem('intervalis-workspace-id');
    }
  }

  setSelectedWorkspace(id: string | null): void {
    this.selectedWorkspaceID = id;
    if (typeof localStorage !== 'undefined') {
      if (id) localStorage.setItem('intervalis-workspace-id', id);
      else localStorage.removeItem('intervalis-workspace-id');
    }
  }

  private async request<T>(path: string, init: RequestInit = {}): Promise<T> {
    const headers = new Headers(init.headers);
    headers.set('Accept', 'application/json');
    if (this.isWorkspaceScoped(path)) {
      if (!this.selectedWorkspaceID) throw new ApiError('Choose a workspace before accessing its resources.', 409);
      headers.set('X-Intervalis-Workspace-ID', this.selectedWorkspaceID);
    }
    if (init.body) headers.set('Content-Type', 'application/json');
    const method = (init.method ?? 'GET').toUpperCase();
    if (!['GET', 'HEAD', 'OPTIONS'].includes(method)) {
      const csrf = this.cookie('intervalis_csrf');
      if (csrf) headers.set('X-Intervalis-CSRF', csrf);
    }

    let response: Response;
    try {
      response = await fetch(`${this.base}${path}`, { ...init, headers, credentials: 'include' });
    } catch {
      throw new ApiError('Core could not be reached. Check the service and network connection.');
    }

    if (!response.ok) {
      const detail = await response.text().catch(() => '');
      let message = response.statusText;
      let issues: ValidationIssue[] = [];
      if (detail && detail.length < 2048) {
        try {
          const payload = JSON.parse(detail) as { error?: unknown; issues?: ValidationIssue[] };
          if (typeof payload.error === 'string') message = payload.error;
          if (Array.isArray(payload.issues)) issues = payload.issues;
        } catch {
          message = detail;
        }
      }
      throw new ApiError(message || 'Request failed (' + response.status + ')', response.status, issues);
    }
    if (response.status === 204) return undefined as T;
    return response.json() as Promise<T>;
  }

  private isWorkspaceScoped(path: string): boolean {
    return /^\/(runs|attempts|scripts|workflows|workflow-versions|workflow-runs|schedules|connections|workspace\/audit-events)(\/|\?|$)/.test(path);
  }

  private cookie(name: string): string {
    if (typeof document === 'undefined') return '';
    const entry = document.cookie.split('; ').find((part) => part.startsWith(name + '='));
    return entry ? decodeURIComponent(entry.slice(name.length + 1)) : '';
  }

  getAuthStatus(): Promise<AuthStatus> {
    return this.request('/auth/status');
  }

  async listWorkspaces(): Promise<WorkspaceRecord[]> {
    const payload = await this.request<{ items?: WorkspaceRecord[] }>('/workspaces');
    return payload.items ?? [];
  }

  async createWorkspace(name: string): Promise<WorkspaceRecord> {
    const payload = await this.request<{ workspace: WorkspaceRecord }>('/workspaces', {
      method: 'POST', body: JSON.stringify({ name })
    });
    return payload.workspace;
  }

  async renameWorkspace(id: string, name: string): Promise<WorkspaceRecord> {
    const payload = await this.request<{ workspace: WorkspaceRecord }>(`/workspaces/${encodeURIComponent(id)}`, {
      method: 'PUT', body: JSON.stringify({ name })
    });
    return payload.workspace;
  }

  async deleteWorkspace(id: string): Promise<void> {
    await this.request<void>(`/workspaces/${encodeURIComponent(id)}`, { method: 'DELETE' });
  }

  async listWorkspaceMembers(workspaceID: string): Promise<WorkspaceMemberRecord[]> {
    const payload = await this.request<{ items?: WorkspaceMemberRecord[] }>(`/workspaces/${encodeURIComponent(workspaceID)}/members`);
    return payload.items ?? [];
  }

  async listConnections(): Promise<WorkspaceConnectionRecord[]> {
    const payload = await this.request<{ items?: WorkspaceConnectionRecord[] }>('/connections');
    return payload.items ?? [];
  }

  async createConnection(input: { name: string; description: string }): Promise<WorkspaceConnectionRecord> {
    const payload = await this.request<{ connection: WorkspaceConnectionRecord }>('/connections', {
      method: 'POST', body: JSON.stringify(input)
    });
    return payload.connection;
  }

  async setConnectionEnabled(id: string, enabled: boolean): Promise<WorkspaceConnectionRecord> {
    const payload = await this.request<{ connection: WorkspaceConnectionRecord }>('/connections/' + encodeURIComponent(id), {
      method: 'PATCH', body: JSON.stringify({ enabled })
    });
    return payload.connection;
  }

  async listConnectionSecrets(id: string): Promise<WorkspaceSecretRecord[]> {
    const payload = await this.request<{ items?: WorkspaceSecretRecord[] }>('/connections/' + encodeURIComponent(id) + '/secrets');
    return payload.items ?? [];
  }

  async putConnectionSecret(id: string, name: string, value: string): Promise<WorkspaceSecretRecord> {
    const payload = await this.request<{ secret: WorkspaceSecretRecord }>(
      '/connections/' + encodeURIComponent(id) + '/secrets/' + encodeURIComponent(name),
      { method: 'PUT', body: JSON.stringify({ value }) }
    );
    return payload.secret;
  }

  async setConnectionSecretEnabled(id: string, name: string, enabled: boolean): Promise<WorkspaceSecretRecord> {
    const payload = await this.request<{ secret: WorkspaceSecretRecord }>(
      '/connections/' + encodeURIComponent(id) + '/secrets/' + encodeURIComponent(name),
      { method: 'PATCH', body: JSON.stringify({ enabled }) }
    );
    return payload.secret;
  }

  addWorkspaceMember(workspaceID: string, email: string, role: string): Promise<void> {
    return this.request(`/workspaces/${encodeURIComponent(workspaceID)}/members`, {
      method: 'POST', body: JSON.stringify({ email, role })
    });
  }

  updateWorkspaceMember(workspaceID: string, userID: string, role: string): Promise<void> {
    return this.request(`/workspaces/${encodeURIComponent(workspaceID)}/members/${encodeURIComponent(userID)}`, {
      method: 'PUT', body: JSON.stringify({ role })
    });
  }

  removeWorkspaceMember(workspaceID: string, userID: string): Promise<void> {
    return this.request(`/workspaces/${encodeURIComponent(workspaceID)}/members/${encodeURIComponent(userID)}`, { method: 'DELETE' });
  }

  async getCurrentUser(): Promise<SessionUser> {
    const payload = await this.request<{ user: SessionUser }>('/auth/me');
    return payload.user;
  }

  getResourceStatus(): Promise<ResourceStatus> {
    return this.request('/system/resources');
  }

  getResourcePolicy(): Promise<ResourcePolicy> {
    return this.request('/system/resource-policy');
  }

  async listUsers(): Promise<ManagedUser[]> {
    const payload = await this.request<{ items?: ManagedUser[] }>('/users');
    return payload.items ?? [];
  }

  async createUser(input: { email: string; password: string; role: string }): Promise<ManagedUser> {
    const payload = await this.request<{ user: ManagedUser }>('/users', { method: 'POST', body: JSON.stringify(input) });
    return payload.user;
  }

  async updateUser(id: string, input: { role?: string; is_active?: boolean; password?: string }): Promise<ManagedUser> {
    const payload = await this.request<{ user: ManagedUser }>('/users/' + encodeURIComponent(id), { method: 'PATCH', body: JSON.stringify(input) });
    return payload.user;
  }

  async listAuditEvents(limit = 50): Promise<AuditEvent[]> {
    const payload = await this.request<{ items?: AuditEvent[] }>('/audit-events?limit=' + limit);
    return payload.items ?? [];
  }

  getRetentionPolicy(): Promise<RetentionPolicy> {
    return this.request('/system/retention');
  }

  updateRetentionPolicy(input: { execution_history_days: number; artifact_days: number }): Promise<RetentionPolicy> {
    return this.request('/system/retention', { method: 'PUT', body: JSON.stringify(input) });
  }

  previewRetention(): Promise<RetentionPreview> {
    return this.request('/system/retention/preview', { method: 'POST', body: '{}' });
  }

  getUsage(window: UsageReport['window']): Promise<UsageReport> {
    return this.request('/system/usage?window=' + encodeURIComponent(window));
  }

  async listRunners(): Promise<RunnerRegistry> {
    return this.request('/system/runners');
  }

  createRunner(input: { id: string; name: string }): Promise<{ runner: RegisteredRunner; token: string }> {
    return this.request('/system/runners', { method: 'POST', body: JSON.stringify(input) });
  }

  revokeRunner(id: string): Promise<RegisteredRunner> {
    return this.request(`/system/runners/${encodeURIComponent(id)}/revoke`, { method: 'POST', body: '{}' });
  }

  rotateRunnerToken(id: string): Promise<{ runner: RegisteredRunner; token: string }> {
    return this.request(`/system/runners/${encodeURIComponent(id)}/rotate-token`, { method: 'POST', body: '{}' });
  }

  async listRuntimeProfiles(): Promise<RuntimeProfileRecord[]> {
    const payload = await this.request<{ items?: RuntimeProfileRecord[] }>('/runtime-profiles');
    return payload.items ?? [];
  }

  async listRuntimeRegistries(): Promise<string[]> {
    const payload = await this.request<{ items?: string[] }>('/runtime-registries');
    return payload.items ?? [];
  }

  createRuntimeProfile(input: { name: string; runtime: string; image: string; source_filename?: string; executable?: string; arguments?: string[]; contract_version?: string }): Promise<RuntimeProfileRecord> {
    return this.request('/runtime-profiles', { method: 'POST', body: JSON.stringify(input) });
  }

  async createRuntimeProfileVersion(id: string, input: { runtime: string; image: string; source_filename?: string; executable?: string; arguments?: string[]; contract_version?: string }): Promise<RuntimeProfileVersion> {
    const payload = await this.request<{ version: RuntimeProfileVersion }>(`/runtime-profiles/${encodeURIComponent(id)}/versions`, { method: 'POST', body: JSON.stringify(input) });
    return payload.version;
  }

  updateRuntimeProfile(id: string, input: { name?: string; active?: boolean }): Promise<RuntimeProfileRecord> {
    return this.request(`/runtime-profiles/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify(input) });
  }

  async listWorkspaceAuditEvents(limit = 100, query = ''): Promise<AuditEvent[]> {
    const payload = await this.request<{ items?: AuditEvent[] }>('/workspace/audit-events?limit=' + limit + '&q=' + encodeURIComponent(query));
    return payload.items ?? [];
  }

  async cancelRun(id: string): Promise<{ id: string; state: string }> {
    return this.request('/runs/' + encodeURIComponent(id) + '/cancel', { method: 'POST', body: '{}' });
  }

  async setup(email: string, password: string, setupToken: string): Promise<void> {
    await this.request('/auth/setup', { method: 'POST', body: JSON.stringify({ email, password, setup_token: setupToken }) });
  }

  async login(email: string, password: string): Promise<void> {
    await this.request('/auth/login', { method: 'POST', body: JSON.stringify({ email, password }) });
  }

  async logout(): Promise<void> {
    await this.request('/auth/logout', { method: 'POST', body: '{}' });
  }

  async listRuns(cursor?: string): Promise<RunPage> {
    const query = cursor ? `?cursor=${encodeURIComponent(cursor)}` : '';
    const payload = await this.request<{ items?: RunRecord[]; next_cursor?: string | null }>(`/runs${query}`);
    return { items: payload.items ?? [], nextCursor: payload.next_cursor ?? null };
  }

  listRuntimeImages(): Promise<{ items: string[] }> {
    return this.request('/runtime-images');
  }

  async checkHealth(): Promise<void> {
    let response: Response;
    try {
      response = await fetch('/healthz', { credentials: 'include' });
    } catch {
      throw new ApiError('Core could not be reached.');
    }
    if (!response.ok) throw new ApiError(`Core health check failed (${response.status}).`, response.status);
  }

  createRun(input: CreateRunInput): Promise<{ id: string; state: RunState }> {
    return this.request('/runs', { method: 'POST', body: JSON.stringify(input) });
  }

  getRun(id: string): Promise<RunRecord> {
    return this.request(`/runs/${encodeURIComponent(id)}`);
  }

  async listAttemptArtifacts(attemptID: string): Promise<ArtifactRecord[]> {
    const payload = await this.request<ArtifactRecord[] | { items?: ArtifactRecord[] }>(`/attempts/${encodeURIComponent(attemptID)}/artifacts`);
    return Array.isArray(payload) ? payload : payload.items ?? [];
  }

  async downloadAttemptArtifact(attemptID: string, artifactID: string): Promise<Blob> {
    if (!this.selectedWorkspaceID) throw new ApiError('Choose a workspace before accessing its resources.', 409);
    const headers = new Headers({ Accept: 'application/octet-stream' });
    headers.set('X-Intervalis-Workspace-ID', this.selectedWorkspaceID);
    let response: Response;
    try {
      response = await fetch(`${this.base}/attempts/${encodeURIComponent(attemptID)}/artifacts/${encodeURIComponent(artifactID)}`, { headers, credentials: 'include' });
    } catch {
      throw new ApiError('Core could not be reached. Check the service and network connection.');
    }
    if (!response.ok) {
      const detail = await response.text().catch(() => '');
      let message = response.statusText;
      if (detail && detail.length < 2048) {
        try {
          const payload = JSON.parse(detail) as { error?: unknown };
          if (typeof payload.error === 'string') message = payload.error;
        } catch { message = detail; }
      }
      throw new ApiError(message || `Request failed (${response.status})`, response.status);
    }
    return response.blob();
  }

  async listScripts(): Promise<ScriptRecord[]> {
    const payload = await this.request<{ items?: ScriptRecord[] }>('/scripts');
    return payload.items ?? [];
  }
  getScript(id: string): Promise<ScriptRecord> {
    return this.request('/scripts/' + encodeURIComponent(id));
  }
  createScript(input: ScriptInput): Promise<ScriptRecord> {
    return this.request('/scripts', { method: 'POST', body: JSON.stringify(input) });
  }
  createScriptDraft(id: string): Promise<ScriptVersion> {
    return this.request('/scripts/' + encodeURIComponent(id) + '/draft', { method: 'POST', body: '{}' });
  }
  createScriptDraftFromVersion(id: string, versionId: string): Promise<ScriptVersion> {
    return this.request('/scripts/' + encodeURIComponent(id) + '/versions/' + encodeURIComponent(versionId) + '/draft', { method: 'POST', body: '{}' });
  }
  updateScriptDraft(id: string, input: ScriptInput): Promise<ScriptVersion> {
    return this.request('/scripts/' + encodeURIComponent(id) + '/draft', { method: 'PATCH', body: JSON.stringify(input) });
  }
  testScriptDraft(id: string, inputs: Record<string, unknown>): Promise<{ id: string; state: RunState }> {
    return this.request('/scripts/' + encodeURIComponent(id) + '/test', {
      method: 'POST', body: JSON.stringify({ inputs })
    });
  }
  publishScript(id: string): Promise<ScriptVersion> {
    return this.request('/scripts/' + encodeURIComponent(id) + '/publish', { method: 'POST', body: '{}' });
  }
  async listWorkflows(): Promise<WorkflowRecord[]> {
    const payload = await this.request<{ items?: WorkflowRecord[] }>('/workflows?limit=100');
    return payload.items ?? [];
  }
  getWorkflow(id: string): Promise<WorkflowRecord> {
    return this.request('/workflows/' + encodeURIComponent(id));
  }
  createWorkflow(name: string, description: string): Promise<WorkflowRecord> {
    const input = { name, description, definition: { tasks: [] } };
    return this.request('/workflows', { method: 'POST', body: JSON.stringify(input) });
  }
  createWorkflowDraft(id: string): Promise<WorkflowVersion> {
    return this.request('/workflows/' + encodeURIComponent(id) + '/draft', { method: 'POST', body: '{}' });
  }
  createWorkflowDraftFromVersion(id: string, versionId: string): Promise<WorkflowVersion> {
    return this.request('/workflows/' + encodeURIComponent(id) + '/versions/' + encodeURIComponent(versionId) + '/draft', { method: 'POST', body: '{}' });
  }
  updateWorkflowDraft(id: string, definition: WorkflowDefinition): Promise<WorkflowVersion> {
    return this.request('/workflows/' + encodeURIComponent(id) + '/draft', { method: 'PATCH', body: JSON.stringify(definition) });
  }
  publishWorkflow(id: string): Promise<WorkflowVersion> {
    return this.request('/workflows/' + encodeURIComponent(id) + '/publish', { method: 'POST', body: '{}' });
  }
  startWorkflowRun(versionId: string, input: Record<string, unknown> = {}): Promise<WorkflowRunRecord> {
    return this.request('/workflow-versions/' + encodeURIComponent(versionId) + '/runs', {
      method: 'POST',
      body: JSON.stringify({ input })
    });
  }
  getWorkflowRun(id: string): Promise<WorkflowRunRecord> {
    return this.request('/workflow-runs/' + encodeURIComponent(id));
  }
  async listWorkflowRuns(options: { limit?: number; cursor?: string; q?: string; state?: string } = {}): Promise<WorkflowRunHistoryPage> {
    const query = new URLSearchParams();
    if (options.limit !== undefined) query.set('limit', String(options.limit));
    if (options.cursor) query.set('cursor', options.cursor);
    if (options.q) query.set('q', options.q);
    if (options.state) query.set('state', options.state);
    const suffix = query.size ? `?${query.toString()}` : '';
    const payload = await this.request<{ items?: WorkflowRunHistoryRecord[]; next_cursor?: string | null }>(`/workflow-runs${suffix}`);
    return { items: payload.items ?? [], nextCursor: payload.next_cursor ?? null };
  }
  rerunWorkflowRun(id: string, workflowVersionId: string): Promise<WorkflowRunRecord> {
    return this.request('/workflow-runs/' + encodeURIComponent(id) + '/rerun', {
      method: 'POST', body: JSON.stringify({ workflow_version_id: workflowVersionId })
    });
  }
  retryWorkflowTask(workflowRunID: string, taskKey: string): Promise<WorkflowTaskRetryResult> {
    return this.request(`/workflow-runs/${encodeURIComponent(workflowRunID)}/tasks/${encodeURIComponent(taskKey)}/retry`, {
      method: 'POST', body: '{}'
    });
  }
  reconcileWorkflowTask(workflowRunID: string, taskKey: string, input: WorkflowTaskReconciliationInput): Promise<{ workflow_run_id: string; task_key: string; decision: string }> {
    return this.request(`/workflow-runs/${encodeURIComponent(workflowRunID)}/tasks/${encodeURIComponent(taskKey)}/reconcile`, {
      method: 'POST', body: JSON.stringify(input)
    });
  }
  cancelWorkflowRun(id: string): Promise<{ id: string; state: string }> {
    return this.request('/workflow-runs/' + encodeURIComponent(id) + '/cancel', { method: 'POST', body: '{}' });
  }
  async listSchedules(): Promise<ScheduleRecord[]> {
    const payload = await this.request<{ items?: ScheduleRecord[] }>('/schedules');
    return payload.items ?? [];
  }
  createSchedule(input: ScheduleInput): Promise<ScheduleRecord> {
    return this.request('/schedules', { method: 'POST', body: JSON.stringify(input) });
  }
  updateSchedule(id: string, input: ScheduleInput): Promise<ScheduleRecord> {
    return this.request('/schedules/' + encodeURIComponent(id), { method: 'PUT', body: JSON.stringify(input) });
  }
  async listScheduleRevisions(id: string): Promise<ScheduleRevision[]> {
    const payload = await this.request<{ items?: ScheduleRevision[] }>('/schedules/' + encodeURIComponent(id) + '/revisions?limit=50');
    return payload.items ?? [];
  }
  async previewSchedule(input: SchedulePreviewInput): Promise<SchedulePreviewItem[]> {
    const payload = await this.request<{ items?: SchedulePreviewItem[] }>('/schedules/preview', {
      method: 'POST', body: JSON.stringify(input)
    });
    return payload.items ?? [];
  }
  async listScheduleOccurrences(id: string): Promise<ScheduledOccurrence[]> {
    const payload = await this.request<{ items?: ScheduledOccurrence[] }>('/schedules/' + encodeURIComponent(id) + '/occurrences');
    return payload.items ?? [];
  }
  setScheduleEnabled(id: string, enabled: boolean): Promise<ScheduleRecord> {
    return this.request('/schedules/' + encodeURIComponent(id) + '/enabled', { method: 'POST', body: JSON.stringify({ enabled }) });
  }
  backfillSchedule(id: string, input: { from: string; through: string; limit: number }): Promise<BackfillResult> {
    return this.request('/schedules/' + encodeURIComponent(id) + '/backfill', { method: 'POST', body: JSON.stringify(input) });
  }
}
