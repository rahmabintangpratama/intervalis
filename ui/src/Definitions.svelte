<script lang="ts">
  import { onMount } from 'svelte';
  import ConfirmDialog from './ConfirmDialog.svelte';
  import IdentifierValue from './IdentifierValue.svelte';
  import Icon from './lib/Icon.svelte';
  import AttemptArtifacts from './AttemptArtifacts.svelte';
  import {
    ApiError, type IntervalisApi, type ScriptInput, type ScriptRecord, type ScriptVersion, type RuntimeProfileRecord,
    type WorkflowDefinition, type WorkflowRecord, type WorkflowTask, type WorkflowTaskCondition, type WorkflowVersion,
    type ValidationIssue, type WorkflowRunRecord, type WorkflowTaskRun, type WorkflowTaskReconciliationInput
  } from './lib/api';
  import { timeLabel } from './lib/format';

  export let api: IntervalisApi;
  export let path = '/scripts';
  export let navigate: (destination: string) => void;
  export let onConnect: () => void;
  export let authRevision = 0;
  export let canOperate = true;
  export let executionEnabled: boolean | null = null;

  type VersionOption = { id: string; label: string; runtime: string; image: string };
  type DAGNode = { task: WorkflowTask; level: number; row: number; x: number; y: number };
  type DAGEdge = { from: string; to: string; x1: number; y1: number; x2: number; y2: number };
  let routeKey = '';
  let initialized = false;
  let loading = false;
  let saving = false;
  let error = '';
  let success = '';
  let issues: ValidationIssue[] = [];
  let scripts: ScriptRecord[] = [];
  let workflows: WorkflowRecord[] = [];
  let workflowSearch = '';
  let workflowStatus = 'all';
  let workflowSort = 'updated';
  let workflowTab: 'overview' | 'graph' | 'versions' = 'overview';
  let scriptDetail: ScriptRecord | null = null;
  let workflowDetail: WorkflowRecord | null = null;
  let workflowRun: WorkflowRunRecord | null = null;
  let canReconcile = false;
  let reconciliationAccessError = '';
  let reconciliationDecision: Record<string, 'succeeded' | 'failed'> = {};
  let reconciliationReason: Record<string, WorkflowTaskReconciliationInput['reason_code']> = {};
  let reconciliationOutputs: Record<string, string> = {};
  let reconciliationErrors: Record<string, string> = {};
  let rerunWorkflowVersions: WorkflowVersion[] = [];
  let rerunVersionId = '';
  let workflowRunTimer: ReturnType<typeof setTimeout> | undefined;
  let selectedScriptVersionId = '';
  let selectedWorkflowVersionId = '';
  let scriptVersions: VersionOption[] = [];
  let allowedImages: string[] = [];
  let runtimeProfiles: RuntimeProfileRecord[] = [];
  let form: ScriptInput = emptyScript();
  let paramsText = '{}';
  let outputsText = '{}';
  let scriptTestInputsText = '{}';
  let scriptTestInputsByScriptId: Record<string, string> = {};
  let workflowName = '';
  let workflowDescription = '';
  let tasks: WorkflowTask[] = [];
  let dagSource = '';
  let taskInputsText: Record<string, string> = {};
  let taskSecretsText: Record<string, string> = {};
  let taskConditionValueText: Record<string, string> = {};
  let workflowRunInputText = '{}';
  let savedScriptSnapshot = '';
  let savedWorkflowSnapshot = '';
  let validationIssues: ValidationIssue[] = [];
  type Confirmation = {
    title: string;
    description: string;
    resource: string;
    consequence: string;
    confirmLabel: string;
  };
  let confirmation: Confirmation | null = null;
  let confirmationAction: (() => Promise<void>) | null = null;
  let confirmationPending = false;
  let confirmationError = '';

  $: segments = path.split('/').filter(Boolean);
  $: resource = segments[0] === 'workflows' ? 'workflows' : segments[0] === 'workflow-runs' ? 'workflow-runs' : 'scripts';
  $: resourceId = segments[1] && segments[1] !== 'new' ? segments[1] : '';
  $: isNew = segments[1] === 'new';
  $: mode = isNew ? 'new' : resourceId ? 'detail' : 'list';
  $: activeScriptVersion = scriptDetail?.versions?.find((version) => version.id === selectedScriptVersionId) ?? scriptDetail?.versions?.[0] ?? null;
  $: pinnedProfile = runtimeProfiles.find((profile) => profile.versions.some((version) => version.id === form.runtime_profile_version_id));
  $: pinnedProfileInactive = !!pinnedProfile && !pinnedProfile.active;
  $: activeWorkflowVersion = workflowDetail?.versions?.find((version) => version.id === selectedWorkflowVersionId) ?? workflowDetail?.versions?.[0] ?? null;
  $: scriptDraft = scriptDetail?.versions?.find((version) => !version.published_at) ?? null;
  $: workflowDraft = workflowDetail?.versions?.find((version) => !version.published_at) ?? null;
  $: scriptReadOnly = !!activeScriptVersion?.published_at;
  $: workflowReadOnly = !!activeWorkflowVersion?.published_at;
  $: scriptDirty = mode === 'detail' && !scriptReadOnly && JSON.stringify({ form, paramsText, outputsText }) !== savedScriptSnapshot;
  $: scriptTestInputBytes = new TextEncoder().encode(scriptTestInputsText).byteLength;
  $: workflowDirty = mode === 'detail' && !workflowReadOnly && JSON.stringify({ tasks, taskInputsText, taskSecretsText, taskConditionValueText }) !== savedWorkflowSnapshot;
  $: if (scriptDirty) success = '';
  $: if (workflowDirty) { success = ''; validationIssues = []; issues = []; }
  $: workflowHasMappedInputs = !!activeWorkflowVersion?.definition.tasks.some((task) => Object.keys(task.inputs ?? {}).length > 0);
  $: visibleWorkflows = workflows.filter((record) => {
    const query = workflowSearch.trim().toLocaleLowerCase();
    if (query && !`${record.name} ${record.description} ${record.id}`.toLocaleLowerCase().includes(query)) return false;
    if (workflowStatus === 'published' && record.published_version == null) return false;
    if (workflowStatus === 'draft' && !(record.version && (!record.published_version || record.version > record.published_version))) return false;
    if (workflowStatus === 'scheduled' && !record.next_run_at) return false;
    return true;
  }).sort((left, right) => {
    if (workflowSort === 'name') return left.name.localeCompare(right.name) || left.id.localeCompare(right.id);
    const leftTime = workflowSort === 'last_run' ? left.last_run_at : workflowSort === 'next_run' ? left.next_run_at : left.updated_at;
    const rightTime = workflowSort === 'last_run' ? right.last_run_at : workflowSort === 'next_run' ? right.next_run_at : right.updated_at;
    if (!leftTime || !rightTime) return leftTime ? -1 : rightTime ? 1 : left.name.localeCompare(right.name);
    return workflowSort === 'next_run' ? leftTime.localeCompare(rightTime) : rightTime.localeCompare(leftTime);
  });
  $: dagLayout = buildDAGLayout(tasks);
  $: title = resource === 'scripts' ? (mode === 'list' ? 'Scripts' : mode === 'new' ? 'New script' : scriptDetail?.name ?? 'Script') : resource === 'workflow-runs' ? 'Workflow run' : (mode === 'list' ? 'Workflows' : mode === 'new' ? 'New workflow' : workflowDetail?.name ?? 'Workflow');

  onMount(() => {
    initialized = true;
    routeKey = path + '|' + authRevision;
    void loadRoute();
    const onVisibilityChange = () => {
      if (document.hidden) {
        if (workflowRunTimer) clearTimeout(workflowRunTimer);
        workflowRunTimer = undefined;
      } else if (path.startsWith('/workflow-runs/')) refreshWorkflowRun();
    };
    document.addEventListener('visibilitychange', onVisibilityChange);
    return () => {
      document.removeEventListener('visibilitychange', onVisibilityChange);
      if (workflowRunTimer) clearTimeout(workflowRunTimer);
    };
  });

  $: if (initialized && routeKey !== path + '|' + authRevision) {
    routeKey = path + '|' + authRevision;
    void loadRoute();
  }

  function emptyScript(): ScriptInput {
    return { name: '', description: '', runtime: 'python', image: '', source: '', parameters: {}, outputs: {} };
  }

  function errorText(value: unknown): string {
    return value instanceof Error ? value.message : 'An unexpected error occurred.';
  }

  function taskCountLabel(count: number): string {
    return `${count} ${count === 1 ? 'task' : 'tasks'}`;
  }

  function buildDAGLayout(items: WorkflowTask[]): { nodes: DAGNode[]; edges: DAGEdge[]; width: number; height: number; valid: boolean } {
    const ids = new Set(items.map((task) => task.id));
    const level = new Map<string, number>();
    const resolved = new Set<string>();
    for (let pass = 0; pass < items.length; pass++) {
      let changed = false;
      for (const task of items) {
        const dependencies = task.depends_on ?? [];
        if (!dependencies.every((dependency) => ids.has(dependency) && resolved.has(dependency))) continue;
        const nextLevel = dependencies.length ? Math.max(...dependencies.map((dependency) => (level.get(dependency) ?? 0) + 1)) : 0;
        if (!resolved.has(task.id) || level.get(task.id) !== nextLevel) changed = true;
        level.set(task.id, nextLevel);
        resolved.add(task.id);
      }
      if (!changed) break;
    }
    const valid = resolved.size === items.length && items.every((task) => (task.depends_on ?? []).every((dependency) => ids.has(dependency)));
    const rows = new Map<number, number>();
    const nodes = items.map((task) => {
      const column = level.get(task.id) ?? 0;
      const row = rows.get(column) ?? 0;
      rows.set(column, row + 1);
      return { task, level: column, row, x: 16 + column * 230, y: 18 + row * 82 };
    });
    const byID = new Map(nodes.map((node) => [node.task.id, node]));
    const edges = items.flatMap((task) => (task.depends_on ?? []).flatMap((dependency) => {
      const from = byID.get(dependency);
      const to = byID.get(task.id);
      return from && to ? [{ from: dependency, to: task.id, x1: from.x + 184, y1: from.y + 27, x2: to.x, y2: to.y + 27 }] : [];
    }));
    const columns = Math.max(1, ...nodes.map((node) => node.level + 1));
    const height = Math.max(104, (Math.max(1, ...rows.values()) * 82) + 18);
    return { nodes, edges, width: columns * 230 + 4, height, valid };
  }

  function toggleDAGEdge(taskID: string) {
    if (!canOperate || workflowReadOnly) return;
    if (!dagSource) { dagSource = taskID; return; }
    const prerequisite = dagSource;
    dagSource = '';
    if (prerequisite === taskID) return;
    const taskIndex = tasks.findIndex((task) => task.id === taskID);
    if (taskIndex < 0) return;
    const current = tasks[taskIndex].depends_on ?? [];
    const next = current.includes(prerequisite) ? current.filter((id) => id !== prerequisite) : [...current, prerequisite];
    updateTask(taskIndex, { depends_on: next });
  }

  async function loadRoute() {
    if (workflowRunTimer) { clearTimeout(workflowRunTimer); workflowRunTimer = undefined; }
    loading = true;
    error = '';
    success = '';
    reconciliationAccessError = '';
    issues = [];
    validationIssues = [];
    const parts = path.split('/').filter(Boolean);
    const kind = parts[0] === 'workflows' ? 'workflows' : parts[0] === 'workflow-runs' ? 'workflow-runs' : 'scripts';
    const id = parts[1] && parts[1] !== 'new' ? parts[1] : '';
    const newPage = parts[1] === 'new';
    try {
      if (kind === 'workflow-runs') {
        workflowRun = await api.getWorkflowRun(id);
        try {
          const currentUser = await api.getCurrentUser();
          canReconcile = currentUser.role === 'admin' || currentUser.role === 'operator';
        } catch (value) {
          canReconcile = false;
          if (value instanceof ApiError && value.status === 401) onConnect();
          else reconciliationAccessError = 'Operator permissions could not be checked. Retry to refresh the run and verify access.';
        }
        const rerunWorkflow = await api.getWorkflow(workflowRun.workflow_id);
        workflowDetail = rerunWorkflow;
        rerunWorkflowVersions = (rerunWorkflow.versions ?? []).filter((version) => !!version.published_at);
        rerunVersionId = rerunWorkflowVersions.some((version) => version.id === workflowRun?.workflow_version_id)
          ? workflowRun.workflow_version_id : (rerunWorkflowVersions[0]?.id ?? '');
        scheduleWorkflowRunPoll(id);
      } else if (kind === 'scripts') {
        if (!id && !newPage) scripts = await api.listScripts();
        else if (newPage) {
          form = emptyScript();
          paramsText = '{}';
          outputsText = '{}';
          const result = await api.listRuntimeImages();
          allowedImages = result.items;
          runtimeProfiles = await api.listRuntimeProfiles();
          const profile = runtimeProfiles.find((item) => item.active);
          const version = profile?.current_version;
          if (version) {
            form.runtime_profile_version_id = version.id;
            form.runtime = version.runtime;
            form.image = version.image;
          } else {
            form.image = allowedImages[0] ?? '';
          }
        } else {
          const result = await Promise.all([api.getScript(id), api.listRuntimeProfiles()]);
          scriptDetail = result[0];
          scriptTestInputsText = scriptTestInputsByScriptId[id] ?? '{}';
          runtimeProfiles = result[1];
          const current = scriptDetail.versions?.find((version) => !version.published_at) ?? scriptDetail.versions?.[0];
          if (current) {
            selectedScriptVersionId = current.id;
            setScriptForm(scriptDetail, current);
          }
        }
      } else {
        if (!id && !newPage) workflows = await api.listWorkflows();
        else if (newPage) {
          workflowName = '';
          workflowDescription = '';
        } else {
          const result = await Promise.all([api.getWorkflow(id), api.listScripts()]);
          workflowDetail = result[0];
          await loadPublishedScriptVersions(result[1]);
          const current = workflowDetail.versions?.find((version) => !version.published_at) ?? workflowDetail.versions?.[0];
          if (current) {
            selectedWorkflowVersionId = current.id;
            setWorkflowDefinition(current.definition);
          }
        }
      }
    } catch (value) {
      error = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally {
      loading = false;
    }
  }

  async function loadPublishedScriptVersions(records: ScriptRecord[]) {
    const details = await Promise.all(records.map((record) => api.getScript(record.id)));
    scriptVersions = details.flatMap((record) => (record.versions ?? [])
      .filter((version) => !!version.published_at)
      .map((version) => ({
        id: version.id,
        label: record.name + ' v' + version.version,
        runtime: version.runtime,
        image: version.image
      })));
  }

  function scriptFormSnapshot() {
    return JSON.stringify({ form, paramsText, outputsText });
  }

  function setScriptForm(record: ScriptRecord, version: ScriptVersion) {
    form = {
      name: record.name,
      description: record.description,
      runtime: version.runtime,
      image: version.image,
      runtime_profile_version_id: version.runtime_profile_version_id,
      source: version.source,
      parameters: version.parameters ?? {},
      outputs: version.outputs ?? {}
    };
    paramsText = JSON.stringify(version.parameters ?? {}, null, 2);
    outputsText = JSON.stringify(version.outputs ?? {}, null, 2);
    savedScriptSnapshot = scriptFormSnapshot();
  }

  function setWorkflowDefinition(definition: WorkflowDefinition) {
    tasks = (definition.tasks ?? []).map((task) => ({
      id: task.id,
      name: task.name,
      script_version_id: task.script_version_id,
      depends_on: [...(task.depends_on ?? [])],
      inputs: task.inputs ?? {},
      condition: task.condition ? { ...task.condition, ref: { ...task.condition.ref } } : undefined
    }));
    taskInputsText = Object.fromEntries(tasks.map((task) => [task.id, JSON.stringify(task.inputs ?? {}, null, 2)]));
    taskSecretsText = Object.fromEntries((definition.tasks ?? []).map((task) => [task.id, JSON.stringify(task.secrets ?? {}, null, 2)]));
    taskConditionValueText = Object.fromEntries(tasks.map((task) => [task.id, task.condition && task.condition.operator !== 'exists' ? JSON.stringify(task.condition.value, null, 2) : '']));
    savedWorkflowSnapshot = JSON.stringify({ tasks, taskInputsText, taskSecretsText, taskConditionValueText });
  }

  function parseJSONField(value: string, label: string): unknown {
    try { return JSON.parse(value); }
    catch { throw new Error(label + ' must contain valid JSON.'); }
  }

  function parseJSONObject(value: string, label: string): Record<string, unknown> {
    const parsed = parseJSONField(value, label);
    if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) {
      throw new Error(label + ' must be a JSON object.');
    }
    return parsed as Record<string, unknown>;
  }

  function scriptPayload(): ScriptInput {
    return {
      ...form,
      parameters: parseJSONObject(paramsText, 'Parameters'),
      outputs: parseJSONObject(outputsText, 'Outputs')
    };
  }

  function selectRuntimeProfileVersion(versionID: string) {
    const profileVersion = runtimeProfiles.flatMap((profile) => profile.versions).find((version) => version.id === versionID);
    if (!profileVersion) return;
    form = { ...form, runtime_profile_version_id: profileVersion.id, runtime: profileVersion.runtime, image: profileVersion.image };
  }

  async function createScript(event: SubmitEvent) {
    event.preventDefault();
    error = '';
    success = '';
    saving = true;
    try {
      const record = await api.createScript(scriptPayload());
      navigate('/scripts/' + encodeURIComponent(record.id));
    } catch (value) {
      error = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { saving = false; }
  }

  async function saveScript() {
    if (!scriptDetail || scriptReadOnly) return;
    error = '';
    success = '';
    saving = true;
    try {
      await api.updateScriptDraft(scriptDetail.id, scriptPayload());
      await loadRoute();
      success = 'Draft saved.';
    } catch (value) {
      error = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { saving = false; }
  }

  async function testScriptDraft() {
    if (!scriptDetail || !scriptDraft || scriptReadOnly || !canOperate || saving) return;
    error = '';
    success = '';
    if (!form.source.trim()) {
      error = 'Add script source before starting a test.';
      return;
    }
    if (!form.image.trim()) {
      error = 'Choose a runtime image before starting a test.';
      return;
    }
    let inputs: Record<string, unknown>;
    try {
      inputs = parseJSONObject(scriptTestInputsText, 'Test inputs');
      if (scriptTestInputBytes > 32 * 1024) throw new Error('Test inputs must be 32 KiB or smaller.');
    } catch (value) {
      error = errorText(value);
      return;
    }
    saving = true;
    try {
      if (scriptDirty) {
        await api.updateScriptDraft(scriptDetail.id, scriptPayload());
        savedScriptSnapshot = scriptFormSnapshot();
      }
      const result = await api.testScriptDraft(scriptDetail.id, inputs);
      navigate('/runs/' + encodeURIComponent(result.id));
    } catch (value) {
      error = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { saving = false; }
  }

  function createScriptDraftFrom(version: ScriptVersion) {
    if (!scriptDetail || scriptDraft || !version.published_at || !canOperate) return;
    requestConfirmation({
      title: 'Create draft from this script version?',
      description: 'Intervalis will copy this immutable version into a new editable draft.',
      resource: `${scriptDetail.name} · v${version.version}`,
      consequence: 'The published version and any runs using it remain unchanged. The new draft becomes the current editable version.',
      confirmLabel: 'Create draft'
    }, async () => {
      saving = true;
      error = '';
      try {
        await api.createScriptDraftFromVersion(scriptDetail!.id, version.id);
        await loadRoute();
        success = `New draft created from script version ${version.version}.`;
      } finally { saving = false; }
    });
  }

  function publishScript() {
    if (!scriptDetail) return;
    requestConfirmation({
      title: 'Publish script version?',
      description: 'This publishes the current draft as an immutable version.',
      resource: scriptDetail.name,
      consequence: 'Published workflow runs will use this exact script version.',
      confirmLabel: 'Publish version'
    }, async () => {
      saving = true;
      error = '';
      try {
        if (scriptDirty) await api.updateScriptDraft(scriptDetail!.id, scriptPayload());
        await api.publishScript(scriptDetail!.id);
        await loadRoute();
        success = 'Script version published.';
      } finally { saving = false; }
    });
  }

  async function createWorkflow(event: SubmitEvent) {
    event.preventDefault();
    error = '';
    success = '';
    saving = true;
    try {
      const record = await api.createWorkflow(workflowName, workflowDescription);
      navigate('/workflows/' + encodeURIComponent(record.id));
    } catch (value) {
      error = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { saving = false; }
  }

  function createWorkflowDraftFrom(version: WorkflowVersion) {
    if (!workflowDetail || workflowDraft || !version.published_at || !canOperate) return;
    requestConfirmation({
      title: 'Create draft from this workflow version?',
      description: 'Intervalis will copy this immutable workflow graph into a new editable draft.',
      resource: `${workflowDetail.name} · v${version.version}`,
      consequence: 'The published graph and existing runs remain unchanged. The new draft becomes the current editable version.',
      confirmLabel: 'Create draft'
    }, async () => {
      saving = true;
      error = '';
      try {
        await api.createWorkflowDraftFromVersion(workflowDetail!.id, version.id);
        await loadRoute();
        success = `New draft created from workflow version ${version.version}.`;
      } finally { saving = false; }
    });
  }

  function addTask() {
    error = '';
    success = '';
    validationIssues = [];
    issues = [];
    let suffix = tasks.length + 1;
    while (tasks.some((task) => task.id === 'task_' + suffix)) suffix++;
    const task: WorkflowTask = { id: 'task_' + suffix, name: 'Task ' + suffix, script_version_id: '', depends_on: [], inputs: {} };
    tasks = [...tasks, task];
    taskInputsText = { ...taskInputsText, [task.id]: '{}' };
    taskSecretsText = { ...taskSecretsText, [task.id]: '{}' };
    taskConditionValueText = { ...taskConditionValueText, [task.id]: '' };
  }

  function updateTask(index: number, changes: Partial<WorkflowTask>) {
    error = '';
    success = '';
    validationIssues = [];
    issues = [];
    const previousId = tasks[index].id;
    const nextId = changes.id ?? previousId;
    tasks = tasks.map((task, taskIndex) => {
      if (taskIndex === index) return { ...task, ...changes };
      if (nextId !== previousId && (task.depends_on?.includes(previousId) || task.condition?.ref.task === previousId)) {
        return {
          ...task,
          depends_on: task.depends_on?.map((id) => id === previousId ? nextId : id),
          condition: task.condition?.ref.task === previousId
            ? { ...task.condition, ref: { ...task.condition.ref, task: nextId } }
            : task.condition
        };
      }
      return task;
    });
    if (nextId !== previousId && taskInputsText[previousId] !== undefined) {
      const inputs = { ...taskInputsText, [nextId]: taskInputsText[previousId] };
      delete inputs[previousId];
      taskInputsText = inputs;
    }
    if (nextId !== previousId && taskSecretsText[previousId] !== undefined) {
      const secrets = { ...taskSecretsText, [nextId]: taskSecretsText[previousId] };
      delete secrets[previousId];
      taskSecretsText = secrets;
    }
    if (nextId !== previousId && taskConditionValueText[previousId] !== undefined) {
      const values = { ...taskConditionValueText, [nextId]: taskConditionValueText[previousId] };
      delete values[previousId];
      taskConditionValueText = values;
    }
  }

  function removeTask(index: number) {
    error = '';
    success = '';
    validationIssues = [];
    issues = [];
    const removedId = tasks[index].id;
    const clearedConditionIds = new Set(tasks
      .filter((task) => task.id !== removedId && task.condition?.ref.task === removedId)
      .map((task) => task.id));
    tasks = tasks.filter((_, taskIndex) => taskIndex !== index)
      .map((task) => ({
        ...task,
        depends_on: (task.depends_on ?? []).filter((id) => id !== removedId),
        condition: clearedConditionIds.has(task.id) ? undefined : task.condition
      }));
    const inputs = { ...taskInputsText };
    delete inputs[removedId];
    taskInputsText = inputs;
    const secrets = { ...taskSecretsText };
    delete secrets[removedId];
    taskSecretsText = secrets;
    const conditionValues = { ...taskConditionValueText };
    delete conditionValues[removedId];
    for (const taskId of clearedConditionIds) delete conditionValues[taskId];
    taskConditionValueText = conditionValues;
  }

  function toggleDependency(taskIndex: number, dependencyId: string, checked: boolean) {
    const current = tasks[taskIndex].depends_on ?? [];
    const dependencies = checked ? [...new Set([...current, dependencyId])] : current.filter((id) => id !== dependencyId);
    updateTask(taskIndex, { depends_on: dependencies });
  }

  function updateTaskCondition(index: number, condition: WorkflowTaskCondition | undefined) {
    updateTask(index, { condition });
  }

  function workflowCondition(task: WorkflowTask): WorkflowTaskCondition | undefined {
    if (!task.condition) return undefined;
    const { ref, operator } = task.condition;
    return {
      ref: { scope: 'task', task: ref.task, path: ref.path },
      operator,
      ...(operator === 'exists' ? {} : { value: parseJSONField(taskConditionValueText[task.id] ?? '', 'Condition value for ' + task.id) })
    };
  }

  function workflowDefinition(): WorkflowDefinition {
    const payload = {
      tasks: tasks.map((task) => ({
        ...task,
        depends_on: task.depends_on?.length ? task.depends_on : undefined,
        inputs: parseJSONObject(taskInputsText[task.id] ?? '{}', 'Inputs for ' + task.id),
        secrets: parseJSONObject(taskSecretsText[task.id] ?? '{}', 'Secret bindings for ' + task.id),
        condition: workflowCondition(task)
      }))
    };
    return payload as unknown as WorkflowDefinition;
  }

  function validateDefinition(): ValidationIssue[] {
    const found: ValidationIssue[] = [];
    if (!tasks.length) found.push({ field: 'tasks', message: 'Add at least one task.' });
    if (tasks.length > 100) found.push({ field: 'tasks', message: 'A workflow can contain at most 100 tasks.' });
    const ids = new Set<string>();
    for (const task of tasks) {
      if (!task.id.trim()) found.push({ task_id: task.id, field: 'id', message: 'Task ID is required.' });
      if (ids.has(task.id)) found.push({ task_id: task.id, field: 'id', message: 'Task IDs must be unique.' });
      ids.add(task.id);
      if (!task.name.trim()) found.push({ task_id: task.id, field: 'name', message: 'Task name is required.' });
      if (!task.script_version_id) found.push({ task_id: task.id, field: 'script_version_id', message: 'Choose a published script version.' });
      else if (!scriptVersions.some((version) => version.id === task.script_version_id)) found.push({ task_id: task.id, field: 'script_version_id', message: 'The script version is not in the published version list.' });
      for (const dependency of task.depends_on ?? []) {
        if (dependency === task.id) found.push({ task_id: task.id, field: 'depends_on', message: 'A task cannot depend on itself.' });
      }
      try { parseJSONObject(taskInputsText[task.id] ?? '{}', 'Inputs for ' + task.id); }
      catch (value) { found.push({ task_id: task.id, field: 'inputs', message: errorText(value) }); }
      if (task.condition) {
        if (!(task.depends_on ?? []).includes(task.condition.ref.task)) found.push({ task_id: task.id, field: 'condition.ref.task', message: 'The condition must reference one of this task’s dependencies.' });
        if (!task.condition.ref.path.trim() || task.condition.ref.path.split('.').some((part) => !part.trim() || part === '$ref')) found.push({ task_id: task.id, field: 'condition.ref.path', message: 'Enter a valid output path using dot notation.' });
        if (task.condition.operator !== 'exists') {
          try { parseJSONField(taskConditionValueText[task.id] ?? '', 'Condition value for ' + task.id); }
          catch (value) { found.push({ task_id: task.id, field: 'condition.value', message: errorText(value) }); }
        }
      }
      try {
        const bindings = parseJSONObject(taskSecretsText[task.id] ?? '{}', 'Secret bindings for ' + task.id);
        if (Object.keys(bindings).length > 32) throw new Error('A task can bind at most 32 secrets.');
        if (JSON.stringify(bindings).length > 16 * 1024) throw new Error('Secret bindings exceed 16 KiB.');
        for (const [envName, binding] of Object.entries(bindings)) {
          if (!/^[A-Z_][A-Z0-9_]{0,127}$/.test(envName)) throw new Error('Secret binding names must be valid uppercase environment variables.');
          if (!binding || typeof binding !== 'object' || Array.isArray(binding)) throw new Error(envName + ' must contain a connection ID and secret name.');
          const value = binding as Record<string, unknown>;
          if (typeof value.connection_id !== 'string' || !/^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i.test(value.connection_id)) throw new Error(envName + ' needs a valid connection ID.');
          if (typeof value.secret_name !== 'string' || !/^[A-Z][A-Z0-9_]{0,127}$/.test(value.secret_name)) throw new Error(envName + ' needs an uppercase secret name, such as API_TOKEN.');
        }
      } catch (value) { found.push({ task_id: task.id, field: 'secrets', message: errorText(value) }); }
    }
    for (const task of tasks) {
      for (const dependency of task.depends_on ?? []) {
        if (!ids.has(dependency)) found.push({ task_id: task.id, field: 'depends_on', message: 'Unknown dependency: ' + dependency });
      }
    }
    if (!found.length) {
      const byId = new Map(tasks.map((task) => [task.id, task]));
      const visiting = new Set<string>();
      const visited = new Set<string>();
      const visit = (id: string): boolean => {
        if (visiting.has(id)) return false;
        if (visited.has(id)) return true;
        visiting.add(id);
        for (const dependency of byId.get(id)?.depends_on ?? []) if (!visit(dependency)) return false;
        visiting.delete(id);
        visited.add(id);
        return true;
      };
      if (tasks.some((task) => !visit(task.id))) found.push({ field: 'tasks', message: 'Dependency edges contain a cycle.' });
    }
    return found;
  }

  function checkWorkflow() {
    issues = [];
    error = '';
    validationIssues = validateDefinition();
    if (!validationIssues.length) success = 'Structure is valid. Publish will also verify published script references on Core.';
    else success = '';
  }

  async function saveWorkflow() {
    if (!workflowDetail || workflowReadOnly) return;
    error = '';
    success = '';
    issues = [];
    validationIssues = validateDefinition();
    if (validationIssues.length) return;
    saving = true;
    try {
      await api.updateWorkflowDraft(workflowDetail.id, workflowDefinition());
      await loadRoute();
      success = 'Draft saved.';
    } catch (value) {
      error = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { saving = false; }
  }

  function publishWorkflow() {
    if (!workflowDetail) return;
    issues = [];
    error = '';
    validationIssues = validateDefinition();
    if (validationIssues.length) return;
    requestConfirmation({
      title: 'Publish workflow version?',
      description: 'This publishes the current workflow draft as an immutable version.',
      resource: workflowDetail.name,
      consequence: 'Every task will be pinned to its selected published script version.',
      confirmLabel: 'Publish version'
    }, async () => {
      saving = true;
      try {
        if (workflowDirty) await api.updateWorkflowDraft(workflowDetail!.id, workflowDefinition());
        await api.publishWorkflow(workflowDetail!.id);
        await loadRoute();
        success = 'Workflow version published.';
      } catch (value) {
        if (value instanceof ApiError && value.status === 422) issues = value.issues;
        throw value;
      } finally { saving = false; }
    });
  }

  function triggerWorkflowRun() {
    if (!activeWorkflowVersion?.published_at) return;
    let input: Record<string, unknown>;
    try {
      input = JSON.parse(workflowRunInputText);
      if (!input || Array.isArray(input) || typeof input !== 'object') throw new Error('Workflow input must be a JSON object.');
    } catch (value) {
      error = value instanceof Error ? value.message : 'Workflow input must be valid JSON.';
      return;
    }
    requestConfirmation({
      title: 'Start workflow run?',
      description: executionEnabled === false
        ? 'Execution is disabled. If you start this run now, it will remain queued until execution is enabled.'
        : 'This queues a run of the selected published workflow version.',
      resource: (workflowDetail?.name ?? 'Workflow') + ' · v' + activeWorkflowVersion.version,
      consequence: 'The run uses the JSON inputs shown here. External side effects are not automatically reversible.',
      confirmLabel: 'Start run'
    }, async () => {
      saving = true;
      error = '';
      success = '';
      try {
        const run = await api.startWorkflowRun(activeWorkflowVersion!.id, input);
        navigate('/workflow-runs/' + encodeURIComponent(run.id));
      } finally { saving = false; }
    });
  }

  function askToRerunWorkflow() {
    if (!workflowRun || !rerunVersionId || !['succeeded', 'failed', 'unknown'].includes(workflowRun.state)) return;
    const selected = rerunWorkflowVersions.find((version) => version.id === rerunVersionId);
    if (!selected) return;
    requestConfirmation({
      title: 'Rerun workflow?',
      description: 'This creates a new run and preserves the original JSON inputs.',
      resource: (workflowDetail?.name ?? 'Workflow') + ' · v' + selected.version,
      consequence: 'The selected published version will be pinned to the new run. External side effects from the previous run may repeat.',
      confirmLabel: 'Create rerun'
    }, async () => {
      saving = true;
      error = '';
      success = '';
      try {
        const run = await api.rerunWorkflowRun(workflowRun!.id, selected.id);
        navigate('/workflow-runs/' + encodeURIComponent(run.id));
      } finally { saving = false; }
    });
  }

  function requestConfirmation(details: Confirmation, action: () => Promise<void>) {
    if (confirmationPending || saving) return;
    confirmation = details;
    confirmationAction = action;
    confirmationError = '';
  }

  function cancelConfirmation() {
    if (confirmationPending) return;
    confirmation = null;
    confirmationAction = null;
    confirmationError = '';
  }

  async function confirmAction() {
    if (!confirmationAction || confirmationPending) return;
    confirmationPending = true;
    confirmationError = '';
    try {
      await confirmationAction();
      confirmation = null;
      confirmationAction = null;
    } catch (value) {
      confirmationError = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { confirmationPending = false; }
  }

  function askToCancelTask(taskRun: WorkflowTaskRun) {
    if (!canOperate || !taskRun.execution_attempt_id) return;
    requestConfirmation({
      title: 'Cancel this task attempt?',
      description: 'Intervalis requests Runner termination. The task remains cancellation requested until the container is stopped and the result is persisted.',
      resource: taskRun.task_name || taskRun.task_key,
      consequence: 'Other independent tasks may continue. External side effects cannot be rolled back.',
      confirmLabel: 'Request cancellation'
    }, async () => {
      await api.cancelRun(taskRun.execution_attempt_id!);
      if (!workflowRun) return;
      workflowRun = await api.getWorkflowRun(workflowRun.id);
      scheduleWorkflowRunPoll(workflowRun.id);
    });
  }

  function askToRetryTask(taskRun: WorkflowTaskRun) {
    if (!canOperate || !workflowRun || workflowRun.state !== 'failed' || !['failed', 'timed_out'].includes(taskRun.state)) return;
    requestConfirmation({
      title: 'Retry this workflow task?',
      description: 'This creates a new attempt for the failed task using the original pinned script and workflow versions.',
      resource: taskRun.task_name || taskRun.task_key,
      consequence: 'The original inputs and resolved secret versions remain pinned. External side effects from the earlier attempt may repeat.',
      confirmLabel: 'Queue retry'
    }, async () => {
      saving = true;
      try {
        await api.retryWorkflowTask(workflowRun!.id, taskRun.task_key);
        workflowRun = await api.getWorkflowRun(workflowRun!.id);
        success = 'Task retry queued with its original pinned versions.';
        scheduleWorkflowRunPoll(workflowRun!.id);
      } finally { saving = false; }
    });
  }

  function reconcileTask(taskRun: WorkflowTaskRun) {
    if (!canReconcile || !workflowRun || workflowRun.state !== 'unknown' || taskRun.state !== 'unknown') return;
    const decision = reconciliationDecision[taskRun.task_key] ?? 'failed';
    const reasonCode = reconciliationReason[taskRun.task_key] ?? 'external_state_verified';
    let outputs: Record<string, unknown> | undefined;
    if (decision === 'succeeded') {
      try {
        const value: unknown = JSON.parse(reconciliationOutputs[taskRun.task_key] ?? '{}');
        if (!value || typeof value !== 'object' || Array.isArray(value)) throw new Error('Outputs must be a JSON object.');
        if (new TextEncoder().encode(JSON.stringify(value)).byteLength > 64 * 1024) throw new Error('Outputs must be 64 KiB or smaller.');
        outputs = value as Record<string, unknown>;
      } catch (value) {
        reconciliationErrors = { ...reconciliationErrors, [taskRun.task_key]: value instanceof Error ? value.message : 'Enter a valid JSON object.' };
        return;
      }
    }
    reconciliationErrors = { ...reconciliationErrors, [taskRun.task_key]: '' };
    requestConfirmation({
      title: `Reconcile task as ${decision}?`,
      description: 'Record an explicit operator decision for an outcome Core could not confirm.',
      resource: taskRun.task_name || taskRun.task_key,
      consequence: decision === 'succeeded'
        ? 'Dependent tasks may become eligible and will use the outputs you provide. Confirm the external result before continuing.'
        : 'Dependent tasks will remain blocked. This decision is audited and cannot be silently reversed.',
      confirmLabel: 'Record reconciliation'
    }, async () => {
      saving = true;
      try {
        await api.reconcileWorkflowTask(workflowRun!.id, taskRun.task_key, { decision, reason_code: reasonCode, ...(outputs ? { outputs } : {}) });
        workflowRun = await api.getWorkflowRun(workflowRun!.id);
        success = 'Operator reconciliation recorded.';
        scheduleWorkflowRunPoll(workflowRun!.id);
      } finally { saving = false; }
    });
  }

  function askToCancelWorkflowRun() {
    if (!canOperate || !workflowRun || !['queued', 'running'].includes(workflowRun.state)) return;
    requestConfirmation({
      title: 'Cancel this workflow run?',
      description: 'Intervalis will prevent new dependent tasks from starting, cancel queued tasks, and request Runner termination for active attempts.',
      resource: workflowRun.id,
      consequence: 'The run remains in cancellation requested state until active containers stop and their outcomes are persisted. External side effects cannot be rolled back.',
      confirmLabel: 'Request workflow cancellation'
    }, async () => {
      await api.cancelWorkflowRun(workflowRun!.id);
      workflowRun = await api.getWorkflowRun(workflowRun!.id);
      scheduleWorkflowRunPoll(workflowRun!.id);
    });
  }

  function scheduleWorkflowRunPoll(id: string) {
    if (workflowRunTimer) clearTimeout(workflowRunTimer);
    if (path !== '/workflow-runs/' + id) return;
    if (!workflowRun) return;
    const activeTaskRemains = workflowRun.tasks?.some((task) => ['queued', 'starting', 'running', 'cancel_requested'].includes(task.state)) ?? false;
    if (['succeeded', 'failed', 'cancelled'].includes(workflowRun.state) || (workflowRun.state === 'unknown' && !activeTaskRemains)) return;
    workflowRunTimer = setTimeout(async () => {
      workflowRunTimer = undefined;
      if (document.hidden || path !== '/workflow-runs/' + id) return;
      try {
        const updated = await api.getWorkflowRun(id);
        if (path !== '/workflow-runs/' + id) return;
        workflowRun = updated;
        scheduleWorkflowRunPoll(id);
      } catch (value) {
        error = errorText(value);
      }
    }, 2000);
  }

  function refreshWorkflowRun() {
    if (document.hidden || !resourceId) return;
    error = '';
    void api.getWorkflowRun(resourceId).then((run) => {
      workflowRun = run;
      scheduleWorkflowRunPoll(resourceId);
    }).catch((value) => { error = errorText(value); });
  }

  function chooseScriptVersion(versionId: string) {
    selectedScriptVersionId = versionId;
    if (scriptDetail) {
      const version = scriptDetail.versions?.find((item) => item.id === versionId);
      if (version) setScriptForm(scriptDetail, version);
    }
    error = '';
    success = '';
  }

  function chooseWorkflowVersion(versionId: string) {
    selectedWorkflowVersionId = versionId;
    const version = workflowDetail?.versions?.find((item) => item.id === versionId);
    if (version) setWorkflowDefinition(version.definition);
    error = '';
    success = '';
    issues = [];
    validationIssues = [];
  }
</script>

<section class="definition-center">
  <div class="page-heading">
    <div><p class="eyebrow">{resource === 'scripts' ? 'Versioned source' : 'Declarative orchestration'}</p><h1>{title}</h1>{#if mode !== 'detail'}<p class="page-description">{resource === 'scripts' ? 'Manage source definitions and immutable published versions.' : 'Build a directed task graph from published script versions.'}</p>{/if}</div>
    {#if mode === 'list' && canOperate}
      <button class="button primary" onclick={() => navigate('/' + resource + '/new')}>Create {resource === 'scripts' ? 'script' : 'workflow'}</button>
    {/if}
  </div>

  {#if error}<div class="definition-alert error" role="alert"><div><strong>{mode === 'detail' ? 'Request was not completed' : 'Could not load this view'}</strong><p>{error}</p></div>{#if mode !== 'new'}<button class="button quiet compact" onclick={loadRoute}>Try again</button>{/if}</div>{/if}
  {#if success}<div class="definition-alert success" role="status">{success}</div>{/if}
  {#if reconciliationAccessError}<div class="definition-alert warning" role="status"><div><strong>Operator permissions unavailable</strong><p>{reconciliationAccessError}</p></div><button class="button quiet compact" onclick={loadRoute}>Retry check</button></div>{/if}

  {#if loading}<div class="loading-state" role="status"><span class="spinner" aria-hidden="true"></span><span>Loading {resource}</span></div>
  {:else if resource === 'workflow-runs' && workflowRun}
    <div class="definition-detail-heading run-detail-heading"><div class="run-identifiers"><div><span class="eyebrow">Workflow run</span><IdentifierValue value={workflowRun.id} label="workflow run ID" /></div><p class="detail-subtitle">Created {timeLabel(workflowRun.created_at)}</p><div><span class="eyebrow">Workflow version</span><IdentifierValue value={workflowRun.workflow_version_id} label="workflow version ID" /></div>{#if workflowRun.rerun_of_id}<div><span class="eyebrow">Rerun of</span><IdentifierValue value={workflowRun.rerun_of_id} label="source workflow run ID" /></div>{/if}</div><div class="definition-actions">{#if canOperate && ['queued','running'].includes(workflowRun.state)}<button class="button danger" onclick={askToCancelWorkflowRun}>Cancel workflow</button>{/if}<button class="button quiet" onclick={refreshWorkflowRun}>Refresh</button><button class="button quiet" onclick={() => navigate('/workflows')}>All workflows</button></div></div>
    <section class="run-summary">
      <div><span class="eyebrow">Workflow run state</span><span class="state-text large" class:success={workflowRun.state === 'succeeded'} class:danger={workflowRun.state === 'failed'} class:running={['queued','running','cancel_requested'].includes(workflowRun.state)}><span class="state-dot"></span>{workflowRun.state.replaceAll('_', ' ')}</span></div>
      <div><span class="eyebrow">Started</span><span>{timeLabel(workflowRun.started_at)}</span></div>
      <div><span class="eyebrow">Finished</span><span>{timeLabel(workflowRun.finished_at)}</span></div>
    </section>
    {#if workflowRun.scheduled_at || workflowRun.data_interval_start || workflowRun.data_interval_end}
      <section class="definition-panel schedule-run-context" aria-labelledby="schedule-run-context-title">
        <div class="definition-panel-heading"><div><h2 id="schedule-run-context-title">Schedule timing</h2><p>Nominal timing is separate from actual start and finish above.</p></div></div>
        <dl class="schedule-run-meta">
          <div><dt>Scheduled time</dt><dd><time datetime={workflowRun.scheduled_at ?? undefined}>{timeLabel(workflowRun.scheduled_at)}</time></dd></div>
          <div class="data-interval"><dt>Data interval · start inclusive, end exclusive</dt><dd><time datetime={workflowRun.data_interval_start ?? undefined}>{timeLabel(workflowRun.data_interval_start)}</time><span aria-hidden="true">to</span><time datetime={workflowRun.data_interval_end ?? undefined}>{timeLabel(workflowRun.data_interval_end)}</time></dd></div>
        </dl>
      </section>
    {/if}
    {#if canOperate && ['succeeded','failed','unknown'].includes(workflowRun.state)}<section class="definition-panel rerun-panel"><div class="definition-panel-heading"><div><h2>Rerun workflow</h2><p>Reuse this run's inputs and choose the exact published workflow version.</p></div></div><div class="rerun-controls"><div class="field"><label for="rerun-workflow-version">Published version</label><div class="select-control-wrap"><select id="rerun-workflow-version" class="text-input select-control" bind:value={rerunVersionId} disabled={!rerunWorkflowVersions.length}><option value="" disabled>Select a published version</option>{#each rerunWorkflowVersions as version (version.id)}<option value={version.id}>v{version.version}{version.id === workflowRun.workflow_version_id ? ' · original version' : ''}</option>{/each}</select><Icon className="select-indicator" name="chevron-down" size="sm" /></div></div><button class="button primary" onclick={askToRerunWorkflow} disabled={saving || !rerunVersionId}>{saving ? 'Creating…' : 'Rerun'}</button></div>{#if workflowRun.state === 'unknown'}<p class="field-hint">This previous run has an unknown outcome. Rerunning may repeat external work that already occurred.</p>{/if}</section>{/if}
    {#if workflowRun.error}<section class="run-error"><h2>Workflow error</h2><pre>{workflowRun.error}</pre></section>{/if}
    <section class="definition-panel run-task-panel"><div class="definition-panel-heading"><h2>Task runs</h2><span class="task-count">{taskCountLabel(workflowRun.tasks?.length ?? 0)}</span></div>
      {#if !workflowRun.tasks?.length}<div class="graph-empty">No task runs.</div>
      {:else}<ol class="task-list run-task-list">{#each workflowRun.tasks as taskRun (taskRun.id)}
        <li class="task-card"><div class="task-card-head">
          <div class="task-identity"><strong title={taskRun.task_name || taskRun.task_key}>{taskRun.task_name || taskRun.task_key}</strong></div>
          <div class="task-run-actions"><span class="state-text" class:success={taskRun.state === 'succeeded'} class:danger={taskRun.state === 'failed'} class:running={['queued','starting','running','cancel_requested'].includes(taskRun.state)}><span class="state-dot"></span>{taskRun.state.replaceAll('_', ' ')}</span>{#if canOperate && taskRun.execution_attempt_id && ['queued','running'].includes(taskRun.state)}<button class="button quiet compact" onclick={() => askToCancelTask(taskRun)}>Cancel task</button>{/if}{#if canOperate && workflowRun.state === 'failed' && ['failed','timed_out'].includes(taskRun.state)}<button class="button quiet compact" onclick={() => askToRetryTask(taskRun)}>Retry task</button>{/if}</div>
        </div>
          <div class="task-run-identifiers"><span class="run-id-line"><span class="eyebrow">Task key</span><IdentifierValue value={taskRun.task_key} label="task key" /></span><span class="run-id-line"><span class="eyebrow">Task run ID</span><IdentifierValue value={taskRun.id} label="task run ID" /></span><span class="run-id-line"><span class="eyebrow">Script version</span><IdentifierValue value={taskRun.script_version_id} label="script version ID" /></span>{#if taskRun.execution_attempt_id}<span class="run-id-line"><span class="eyebrow">Execution attempt ID</span><IdentifierValue value={taskRun.execution_attempt_id} label="execution attempt ID" /></span>{:else}<span class="run-attempt-pending">No attempt yet</span>{/if}</div>
          <dl class="task-run-meta"><div><dt>Depends on</dt><dd>{(taskRun.depends_on ?? []).join(', ') || 'None'}</dd></div><div><dt>Timeout</dt><dd>{taskRun.timeout_seconds}s</dd></div><div><dt>Started</dt><dd>{timeLabel(taskRun.started_at)}</dd></div><div><dt>Finished</dt><dd>{timeLabel(taskRun.finished_at)}</dd></div>{#if taskRun.exit_code !== undefined && taskRun.exit_code !== null}<div><dt>Exit code</dt><dd>{taskRun.exit_code}</dd></div>{/if}</dl>
          {#if taskRun.execution_attempt_id}<p class="field-hint">Effective limits: {#if taskRun.effective_limits}{Math.round(taskRun.effective_limits.memory_bytes / 1024 ** 2)} MiB memory · {taskRun.effective_limits.cpu_cores.toFixed(2)} CPU · {taskRun.effective_limits.pid_limit} PIDs · {Math.round(taskRun.effective_limits.tmpfs_bytes / 1024 ** 2)} MiB tmpfs{:else}not recorded{/if}</p>{/if}
          {#if taskRun.execution_attempt_id}<p class="field-hint">Container peak observed (sampled): {#if taskRun.observed_usage}{(taskRun.observed_usage.peak_cpu_millicores / 1000).toFixed(2)} CPU cores · {Math.round(taskRun.observed_usage.peak_memory_bytes / 1024 ** 2)} MiB memory · {taskRun.observed_usage.samples} samples{:else}no samples recorded{/if}. Samples can miss spikes between readings; enforced limits are shown separately.</p>{/if}
          {#if taskRun.input_snapshot && Object.keys(taskRun.input_snapshot as Record<string, unknown>).length}<details class="task-logs"><summary><span>Structured inputs</span><Icon name="chevron-down" size="sm" /></summary><pre>{JSON.stringify(taskRun.input_snapshot, null, 2)}</pre></details>{/if}
          {#if taskRun.output_snapshot && Object.keys(taskRun.output_snapshot as Record<string, unknown>).length}<details class="task-logs"><summary><span>Structured outputs</span><Icon name="chevron-down" size="sm" /></summary><pre>{JSON.stringify(taskRun.output_snapshot, null, 2)}</pre></details>{/if}
          {#if taskRun.error}<div class="run-error compact-error"><h3>Task error</h3><pre>{taskRun.error}</pre></div>{/if}
          {#if taskRun.logs}<details class="task-logs"><summary><span>Task output</span><Icon name="chevron-down" size="sm" /></summary><pre>{taskRun.logs}</pre></details>{/if}
          {#if canReconcile && workflowRun.state === 'unknown' && taskRun.state === 'unknown'}
            <section class="task-reconciliation" aria-labelledby={'reconcile-title-' + taskRun.id}>
              <div><h3 id={'reconcile-title-' + taskRun.id}>Operator reconciliation</h3><p>Confirm the external outcome before allowing dependent tasks to proceed. This decision is audited.</p></div>
              <div class="reconciliation-fields">
                <div class="field"><label for={'reconcile-decision-' + taskRun.id}>Confirmed outcome</label><div class="select-control-wrap"><select id={'reconcile-decision-' + taskRun.id} class="text-input select-control" value={reconciliationDecision[taskRun.task_key] ?? 'failed'} onchange={(event) => { const decision = event.currentTarget.value as 'succeeded' | 'failed'; reconciliationDecision = { ...reconciliationDecision, [taskRun.task_key]: decision }; if (decision === 'succeeded' && reconciliationReason[taskRun.task_key] !== 'external_state_verified') reconciliationReason = { ...reconciliationReason, [taskRun.task_key]: 'external_state_verified' }; reconciliationErrors = { ...reconciliationErrors, [taskRun.task_key]: '' }; }}><option value="failed">Failed</option><option value="succeeded">Succeeded</option></select><Icon className="select-indicator" name="chevron-down" size="sm" /></div></div>
                <div class="field"><label for={'reconcile-reason-' + taskRun.id}>Evidence code</label><div class="select-control-wrap"><select id={'reconcile-reason-' + taskRun.id} class="text-input select-control" value={reconciliationReason[taskRun.task_key] ?? 'external_state_verified'} onchange={(event) => { reconciliationReason = { ...reconciliationReason, [taskRun.task_key]: event.currentTarget.value as WorkflowTaskReconciliationInput['reason_code'] }; }}><option value="external_state_verified">External state verified</option>{#if (reconciliationDecision[taskRun.task_key] ?? 'failed') === 'failed'}<option value="no_external_effects">No external effects occurred</option><option value="compensation_completed">Compensation completed</option>{/if}</select><Icon className="select-indicator" name="chevron-down" size="sm" /></div></div>
                {#if (reconciliationDecision[taskRun.task_key] ?? 'failed') === 'succeeded'}<div class="field full"><label for={'reconcile-outputs-' + taskRun.id}>Confirmed outputs (JSON object)</label><textarea id={'reconcile-outputs-' + taskRun.id} class="code-editor json-editor" value={reconciliationOutputs[taskRun.task_key] ?? '{}'} spellcheck="false" oninput={(event) => { reconciliationOutputs = { ...reconciliationOutputs, [taskRun.task_key]: event.currentTarget.value }; reconciliationErrors = { ...reconciliationErrors, [taskRun.task_key]: '' }; }}></textarea><small>Provide the task outputs that downstream mappings should receive. Core validates these against the pinned script version.</small></div>{/if}
              </div>
              {#if reconciliationErrors[taskRun.task_key]}<p class="reconciliation-error" role="alert">{reconciliationErrors[taskRun.task_key]}</p>{/if}
              <div class="reconciliation-submit"><button class="button quiet" onclick={() => reconcileTask(taskRun)} disabled={saving}>Review and reconcile</button></div>
            </section>
          {/if}
          {#if taskRun.execution_attempt_id}<AttemptArtifacts api={api} attemptID={taskRun.execution_attempt_id} refreshWhileActive={['queued', 'starting', 'running', 'cancel_requested'].includes(taskRun.state)} onConnect={onConnect} />{/if}
        </li>
      {/each}</ol>{/if}
    </section>
  {:else if resource === 'scripts' && mode === 'list'}
    {#if error}
      <div class="definition-empty"><h2>Scripts unavailable</h2><p>Use Try again after resolving the API error above.</p></div>
    {:else if scripts.length === 0}
      <div class="definition-empty"><h2>No scripts</h2><p>{canOperate ? 'Create a draft with its runtime and source. A published version can then be selected by a workflow.' : 'No script definitions are available in this instance.'}</p></div>
    {:else}
      <div class="definition-table-wrap"><table class="definition-table"><thead><tr><th>Name</th><th>Description</th><th>Updated</th></tr></thead><tbody>{#each scripts as record (record.id)}<tr><td data-label="Name"><a href={'/scripts/' + record.id} onclick={(event) => { event.preventDefault(); navigate('/scripts/' + record.id); }}>{record.name}</a><span class="record-id mono">{record.id}</span></td><td data-label="Description">{record.description || 'No description'}</td><td data-label="Updated">{timeLabel(record.updated_at)}</td></tr>{/each}</tbody></table></div>
    {/if}
  {:else if resource === 'scripts' && mode === 'new'}
    <form class="definition-form" onsubmit={createScript}>
      <section class="definition-panel"><div class="definition-panel-heading"><div><h2>Script definition</h2><p>Source and runtime settings are saved together as a draft.</p></div></div>
        <div class="form-grid script-editor-grid"><div class="field full script-name-field"><label for="script-name">Name</label><input id="script-name" class="text-input" bind:value={form.name} maxlength="120" required /></div>
        <div class="field full script-description-field"><label for="script-description">Description</label><textarea id="script-description" class="text-input text-area" bind:value={form.description} rows="2"></textarea></div>
        {#if runtimeProfiles.some((profile) => profile.active)}
          <div class="field full script-runtime-field"><label for="script-runtime-profile">Runtime profile version</label><div class="select-control-wrap"><select id="script-runtime-profile" class="text-input select-control" value={form.runtime_profile_version_id ?? ''} onchange={(event) => selectRuntimeProfileVersion(event.currentTarget.value)} required>{#each runtimeProfiles.filter((profile) => profile.active) as profile (profile.id)}{#each profile.versions as version (version.id)}<option value={version.id}>{profile.name} · v{version.version} · {version.runtime}</option>{/each}{/each}</select><Icon className="select-indicator" name="chevron-down" size="sm" /></div><small>Published scripts pin the selected immutable version and its digest-pinned image.</small></div>
        {:else}
          <div class="field script-runtime-field"><label for="script-runtime">Runtime</label><input id="script-runtime" class="text-input" bind:value={form.runtime} placeholder="python" required /></div>
          <div class="field script-image-field"><label for="script-image">Approved image</label><div class="select-control-wrap"><select id="script-image" class="text-input select-control" bind:value={form.image} required disabled={!allowedImages.length}>{#each allowedImages as allowed}<option value={allowed}>{allowed}</option>{/each}</select><Icon className="select-indicator" name="chevron-down" size="sm" /></div>{#if !allowedImages.length}<small>Sign in and configure an approved runtime image before creating a script.</small>{/if}</div>
        {/if}
        <div class="field full script-source-field"><label for="script-source-new">Source</label><textarea id="script-source-new" class="code-editor definition-code" bind:value={form.source} spellcheck="false" required></textarea></div>
        <div class="field script-parameters-field"><label for="script-parameters-new">Parameters schema (JSON)</label><textarea id="script-parameters-new" class="code-editor json-editor" bind:value={paramsText} spellcheck="false"></textarea></div>
        <div class="field script-outputs-field"><label for="script-outputs-new">Outputs schema (JSON)</label><textarea id="script-outputs-new" class="code-editor json-editor" bind:value={outputsText} spellcheck="false"></textarea></div></div>
      </section>
      <div class="definition-actions"><button type="button" class="button quiet" onclick={() => navigate('/scripts')}>Cancel</button><button type="submit" class="button primary" disabled={saving || (!allowedImages.length && !runtimeProfiles.some((profile) => profile.active))}>{saving ? 'Creating…' : 'Create draft'}</button></div>
    </form>
  {:else if resource === 'scripts' && mode === 'detail' && scriptDetail}
    <div class="definition-detail-heading"><div><p class="record-id mono">{scriptDetail.id}</p><p class="detail-subtitle">{scriptDetail.description || 'No description'}</p></div><div class="definition-actions">
      {#if canOperate && !scriptDraft && activeScriptVersion?.published_at}<button class="button quiet" onclick={() => createScriptDraftFrom(activeScriptVersion!)} disabled={saving}>Create draft from v{activeScriptVersion.version}</button>{/if}
      {#if canOperate && scriptDraft && !scriptReadOnly}<button class="button quiet" onclick={testScriptDraft} disabled={saving || !form.source.trim() || !form.image.trim() || scriptTestInputBytes > 32 * 1024}>{saving ? 'Saving and testing…' : 'Save and test draft'}</button>{/if}
      {#if canOperate && scriptDraft && !scriptReadOnly}<button class="button quiet" onclick={saveScript} disabled={saving || !scriptDirty}>{saving ? 'Saving…' : 'Save draft'}</button><button class="button primary" onclick={publishScript} disabled={saving}>{saving ? 'Publishing…' : 'Publish version'}</button>{/if}
    </div></div>
    <div class="version-bar"><label for="script-version">Version history</label><div class="select-control-wrap version-select"><select id="script-version" class="text-input select-control" bind:value={selectedScriptVersionId} onchange={(event) => chooseScriptVersion(event.currentTarget.value)}>{#each scriptDetail.versions ?? [] as version (version.id)}<option value={version.id}>v{version.version} · {version.published_at ? 'Published ' + timeLabel(version.published_at) : 'Draft'}</option>{/each}</select><Icon className="select-indicator" name="chevron-down" size="sm" /></div>{#if scriptReadOnly}<span class="read-only-tag">Immutable</span>{:else}<span class="draft-tag">Draft</span>{/if}</div>
    {#if canOperate && scriptDraft && scriptReadOnly}<p class="version-note">A draft already exists. Publish or finish that draft before creating another one from version history.</p>{/if}
    {#if activeScriptVersion}<div class="definition-form">
      <section class="definition-panel"><div class="definition-panel-heading"><div><h2>{scriptReadOnly ? 'Published source' : 'Draft source'}</h2><p>Published versions are immutable. Create a new draft to make changes.</p>{#if !scriptReadOnly && canOperate}<p>Save and test uses the workspace-scoped saved draft. Inputs are validated against its declared parameter schema, and testing does not publish a version.</p>{/if}</div></div>
        <div class="form-grid script-editor-grid"><div class="field full script-name-field"><label for="script-name-detail">Name</label><input id="script-name-detail" class="text-input" bind:value={form.name} readonly={scriptReadOnly || !canOperate} /></div>
        <div class="field full script-description-field"><label for="script-description-detail">Description</label><textarea id="script-description-detail" class="text-input text-area" bind:value={form.description} rows="2" readonly={scriptReadOnly || !canOperate}></textarea></div>
        {#if !scriptReadOnly && (runtimeProfiles.some((profile) => profile.active) || pinnedProfileInactive)}
          <div class="field full script-runtime-field"><label for="script-runtime-profile-detail">Runtime profile version</label><div class="select-control-wrap"><select id="script-runtime-profile-detail" class="text-input select-control" value={form.runtime_profile_version_id ?? ''} onchange={(event) => selectRuntimeProfileVersion(event.currentTarget.value)}>{#if pinnedProfileInactive}<option value={form.runtime_profile_version_id ?? ''} disabled>{pinnedProfile?.name} · pinned inactive version</option>{/if}{#each runtimeProfiles.filter((profile) => profile.active) as profile (profile.id)}{#each profile.versions as version (version.id)}<option value={version.id}>{profile.name} · v{version.version} · {version.runtime}</option>{/each}{/each}</select><Icon className="select-indicator" name="chevron-down" size="sm" /></div>{#if pinnedProfileInactive}<small>This draft can retain its pinned version, but cannot be published while the profile is inactive. Select an active version to migrate it, or reactivate the profile in administration.</small>{/if}</div>
        {:else}<div class="field script-runtime-field"><label for="script-runtime-detail">Runtime</label><input id="script-runtime-detail" class="text-input" bind:value={form.runtime} readonly={scriptReadOnly || !canOperate} /></div>{/if}
        <div class="field script-image-field"><label for="script-image-detail">OCI image</label><input id="script-image-detail" class="text-input mono" bind:value={form.image} readonly /></div>
        <div class="field full script-source-field"><label for="script-source-detail">Source</label><textarea id="script-source-detail" class="code-editor definition-code" bind:value={form.source} spellcheck="false" readonly={scriptReadOnly || !canOperate}></textarea></div>
        <div class="field script-parameters-field"><label for="script-parameters-detail">Parameters schema (JSON)</label><textarea id="script-parameters-detail" class="code-editor json-editor" bind:value={paramsText} spellcheck="false" readonly={scriptReadOnly || !canOperate}></textarea></div>
        <div class="field script-outputs-field"><label for="script-outputs-detail">Outputs schema (JSON)</label><textarea id="script-outputs-detail" class="code-editor json-editor" bind:value={outputsText} spellcheck="false" readonly={scriptReadOnly || !canOperate}></textarea></div>
        {#if scriptDraft && !scriptReadOnly && canOperate}<div class="field full script-test-inputs-field"><label for="script-test-inputs">Test inputs (JSON object)</label><textarea id="script-test-inputs" class="code-editor json-editor script-test-inputs" value={scriptTestInputsText} spellcheck="false" readonly={saving} aria-describedby="script-test-inputs-help" oninput={(event) => { scriptTestInputsText = event.currentTarget.value; scriptTestInputsByScriptId = { ...scriptTestInputsByScriptId, [scriptDetail!.id]: scriptTestInputsText }; }}></textarea><small id="script-test-inputs-help">Provide the inputs for this test. Core validates them against the declared parameter schema. Maximum size: 32 KiB ({scriptTestInputBytes} bytes).</small></div>{/if}
        <div class="field full script-hash-field"><label for="script-hash">Source SHA-256</label><code id="script-hash" class="hash-value">{activeScriptVersion.source_sha256}</code></div></div>
      </section>
    </div>{/if}
  {:else if resource === 'workflows' && mode === 'list'}
    {#if error}
      <div class="definition-empty"><h2>Workflows unavailable</h2><p>Use Try again after resolving the API error above.</p></div>
    {:else if workflows.length === 0}
      <div class="definition-empty"><h2>No workflows</h2><p>{canOperate ? 'Create a workflow, add tasks that use published script versions, then check and publish its graph.' : 'No workflow definitions are available in this instance.'}</p></div>
    {:else}
      <div class="workflow-list-controls">
        <label class="workflow-search"><span class="visually-hidden">Search workflows</span><input class="text-input" type="search" placeholder="Search workflows" bind:value={workflowSearch} /></label>
        <label><span class="visually-hidden">Filter workflows by status</span><div class="select-control-wrap"><select class="text-input select-control" bind:value={workflowStatus}><option value="all">All statuses</option><option value="published">Published</option><option value="draft">Draft</option><option value="scheduled">Scheduled</option></select><Icon className="select-indicator" name="chevron-down" size="sm" /></div></label>
        <label><span class="visually-hidden">Sort workflows</span><div class="select-control-wrap"><select class="text-input select-control" bind:value={workflowSort}><option value="updated">Sort: updated</option><option value="name">Sort: name</option><option value="last_run">Sort: last execution</option><option value="next_run">Sort: next execution</option></select><Icon className="select-indicator" name="chevron-down" size="sm" /></div></label>
      </div>
      {#if visibleWorkflows.length === 0}<div class="definition-empty workflow-no-matches"><h2>No matching workflows</h2><p>Change the search or status filter and try again.</p><button class="button quiet compact" onclick={() => { workflowSearch = ''; workflowStatus = 'all'; }}>Clear filters</button></div>
      {:else}<div class="definition-table-wrap"><table class="definition-table workflow-table"><thead><tr><th scope="col">Name</th><th scope="col">Version</th><th scope="col">Status</th><th scope="col">Tasks</th><th scope="col">Last execution</th><th scope="col">Next scheduled</th></tr></thead><tbody>{#each visibleWorkflows as record (record.id)}<tr><td data-label="Name"><a href={'/workflows/' + record.id} onclick={(event) => { event.preventDefault(); navigate('/workflows/' + record.id); }}>{record.name}</a>{#if record.description}<span class="workflow-description">{record.description}</span>{/if}<span class="record-id mono">{record.id}</span></td><td data-label="Version">{record.published_version ? `v${record.published_version}` : '—'}{#if record.version && record.version !== record.published_version}<span class="workflow-draft-version">Draft v{record.version}</span>{/if}</td><td data-label="Status"><span class="workflow-status" class:draft={record.version && (!record.published_version || record.version > record.published_version)}>{record.version && (!record.published_version || record.version > record.published_version) ? 'Draft' : 'Published'}</span></td><td data-label="Tasks">{record.task_count ?? 0}</td><td data-label="Last execution">{record.last_run_at ? timeLabel(record.last_run_at) : '—'}{#if record.last_run_state}<span class="workflow-run-state">{record.last_run_state.replaceAll('_', ' ')}</span>{/if}</td><td data-label="Next scheduled">{record.next_run_at ? timeLabel(record.next_run_at) : '—'}</td></tr>{/each}</tbody></table></div>{/if}
    {/if}
  {:else if resource === 'workflows' && mode === 'new'}
    <form class="definition-form narrow-form" onsubmit={createWorkflow}>
      <section class="definition-panel"><div class="definition-panel-heading"><div><h2>Workflow definition</h2><p>First create the definition, then add tasks and dependency edges in its draft.</p></div></div>
        <div class="form-grid"><div class="field full"><label for="workflow-name">Name</label><input id="workflow-name" class="text-input" bind:value={workflowName} maxlength="120" required /></div>
        <div class="field full"><label for="workflow-description">Description</label><textarea id="workflow-description" class="text-input text-area" bind:value={workflowDescription} rows="3"></textarea></div></div>
      </section>
      <div class="definition-actions"><button type="button" class="button quiet" onclick={() => navigate('/workflows')}>Cancel</button><button type="submit" class="button primary" disabled={saving}>{saving ? 'Creating…' : 'Create workflow draft'}</button></div>
    </form>
  {:else if resource === 'workflows' && mode === 'detail' && workflowDetail}
    <div class="definition-detail-heading workflow-detail-toolbar"><div class="workflow-title-block"><p class="record-id mono">{workflowDetail.id}</p><p class="detail-subtitle">{workflowDetail.description || 'No description'}</p></div><div class="definition-actions">
      {#if canOperate && !workflowDraft && activeWorkflowVersion?.published_at}<button class="button quiet" onclick={() => createWorkflowDraftFrom(activeWorkflowVersion!)} disabled={saving}>Create draft from v{activeWorkflowVersion.version}</button>{/if}
      {#if canOperate && workflowReadOnly && activeWorkflowVersion?.published_at}
        <button class="button primary" onclick={triggerWorkflowRun} disabled={saving}>{saving ? 'Starting…' : 'Start run'}</button>
      {/if}
      {#if canOperate && workflowDraft && !workflowReadOnly}<button class="button quiet" onclick={checkWorkflow} disabled={saving}>Check structure</button><button class="button quiet" onclick={saveWorkflow} disabled={saving || !workflowDirty}>{saving ? 'Saving…' : 'Save draft'}</button><button class="button primary" onclick={publishWorkflow} disabled={saving}>{saving ? 'Publishing…' : 'Publish version'}</button>{/if}
    </div></div>
    <div class="workflow-detail-tabs" role="group" aria-label="Workflow sections">
      <button type="button" aria-pressed={workflowTab === 'overview'} class:active={workflowTab === 'overview'} onclick={() => workflowTab = 'overview'}>Overview</button>
      <button type="button" aria-pressed={workflowTab === 'graph'} class:active={workflowTab === 'graph'} onclick={() => workflowTab = 'graph'}>Graph &amp; tasks</button>
      <button type="button" aria-pressed={workflowTab === 'versions'} class:active={workflowTab === 'versions'} onclick={() => workflowTab = 'versions'}>Versions</button>
    </div>
    {#if workflowTab === 'overview' && activeWorkflowVersion}
      <section class="workflow-overview" aria-label="Workflow overview">
        <dl class="workflow-overview-facts"><div><dt>Selected version</dt><dd>v{activeWorkflowVersion.version} · {workflowReadOnly ? 'Published' : 'Draft'}</dd></div><div><dt>Tasks</dt><dd>{taskCountLabel(activeWorkflowVersion.definition.tasks.length)}</dd></div><div><dt>Publication</dt><dd>{activeWorkflowVersion.published_at ? timeLabel(activeWorkflowVersion.published_at) : 'Not published'}</dd></div></dl>
        {#if canOperate && workflowReadOnly}<div class="field workflow-run-input"><label for="workflow-run-input">Workflow inputs (JSON object)</label><textarea id="workflow-run-input" class="code-editor json-editor" bind:value={workflowRunInputText} spellcheck="false" disabled={saving}></textarea></div>{/if}
      </section>
    {/if}
    {#if workflowTab === 'versions'}
      <section class="workflow-versions-panel" aria-label="Workflow versions">
        <div class="version-bar"><label for="workflow-version">Version history</label><div class="select-control-wrap version-select"><select id="workflow-version" class="text-input select-control" bind:value={selectedWorkflowVersionId} onchange={(event) => chooseWorkflowVersion(event.currentTarget.value)}>{#each workflowDetail.versions ?? [] as version (version.id)}<option value={version.id}>v{version.version} · {version.published_at ? 'Published ' + timeLabel(version.published_at) : 'Draft'}</option>{/each}</select><Icon className="select-indicator" name="chevron-down" size="sm" /></div>{#if workflowReadOnly}<span class="read-only-tag">Immutable</span>{:else}<span class="draft-tag">Draft</span>{/if}</div>
        {#if canOperate && workflowDraft && workflowReadOnly}<p class="version-note">A draft already exists. Publish or finish that draft before creating another one from version history.</p>{/if}
        <ol class="workflow-version-list">{#each workflowDetail.versions ?? [] as version (version.id)}<li><span class="version-number">v{version.version}</span><span>{version.published_at ? 'Published' : 'Draft'}</span><time>{timeLabel(version.published_at ?? version.created_at)}</time><span>{taskCountLabel(version.definition.tasks.length)}</span></li>{/each}</ol>
      </section>
    {/if}
    {#if activeWorkflowVersion}
    {#if workflowTab === 'graph'}
      <section class="definition-panel graph-panel" aria-label="Workflow graph and tasks"><div class="definition-panel-heading"><div><h2>{workflowReadOnly ? 'Published graph' : 'Workflow graph'}</h2><p>Each dependency connects a prerequisite task to the task that waits for it.</p></div>{#if canOperate && !workflowReadOnly}<button class="button quiet compact" onclick={addTask} disabled={tasks.length >= 100}>Add task</button>{/if}</div>
        {#if tasks.length === 0}<div class="graph-empty">No tasks in this version.{#if canOperate && !workflowReadOnly}<span> Add a task to begin.</span>{/if}</div>{:else}
          <div class="dag-preview-shell"><div class="dag-preview-heading"><div><strong>Dependency map</strong><p>{#if canOperate && !workflowReadOnly}Select a prerequisite node, then a dependent node to toggle an edge. The dependency checkboxes below provide the structured editing alternative.{:else}Read-only view of task dependencies. The structured task list below contains the accessible details.{/if}</p></div><span class="dag-status" class:invalid={!dagLayout.valid}>{dagLayout.valid ? `${tasks.length} tasks · ${dagLayout.edges.length} dependencies` : 'Resolve missing or cyclic dependencies'}</span></div>
            {#if canOperate && !workflowReadOnly && dagSource}<p class="dag-selection" role="status">Choose the task that depends on <strong>{tasks.find((task) => task.id === dagSource)?.name ?? dagSource}</strong>. Select the same node again to clear.</p>{/if}
            <div class="dag-scroll"><svg class="dag-svg" width={dagLayout.width} height={dagLayout.height} viewBox={`0 0 ${dagLayout.width} ${dagLayout.height}`} role="group" aria-label="Workflow dependency map">
              <defs><marker id="workflow-edge-arrow" markerWidth="8" markerHeight="8" refX="7" refY="4" orient="auto"><path d="M0,0 L8,4 L0,8 z" fill="var(--muted)" /></marker></defs>
              {#each dagLayout.edges as edge (`${edge.from}-${edge.to}`)}<line class="dag-edge" x1={edge.x1} y1={edge.y1} x2={edge.x2 - 6} y2={edge.y2} marker-end="url(#workflow-edge-arrow)" />{/each}
              {#each dagLayout.nodes as node (node.task.id)}
                <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
                <g class:dag-selected={dagSource === node.task.id} class:dag-interactive={canOperate && !workflowReadOnly} class="dag-node" role={canOperate && !workflowReadOnly ? 'button' : 'img'} tabindex={canOperate && !workflowReadOnly ? 0 : undefined} aria-pressed={canOperate && !workflowReadOnly ? dagSource === node.task.id : undefined} aria-label={`${node.task.name || node.task.id}, ${node.task.depends_on?.length ?? 0} dependencies`} transform={`translate(${node.x} ${node.y})`} onclick={canOperate && !workflowReadOnly ? () => toggleDAGEdge(node.task.id) : undefined} onkeydown={canOperate && !workflowReadOnly ? (event) => { if (event.key === 'Enter' || event.key === ' ') { event.preventDefault(); toggleDAGEdge(node.task.id); } } : undefined}>
                  <title>{node.task.name || node.task.id} · {node.task.id}</title><rect x="0" y="0" width="184" height="54" rx="7" /><text class="dag-node-title" x="11" y="22">{(node.task.name || 'Unnamed task').slice(0, 22)}{(node.task.name || 'Unnamed task').length > 22 ? '…' : ''}</text><text class="dag-node-id" x="11" y="40">{node.task.id.slice(0, 18)}{node.task.id.length > 18 ? '…' : ''}</text>
                </g>
              {/each}
            </svg></div>
          </div>
          <ol class="task-list">{#each tasks as task, index (task.id)}
              <li class="task-card"><div class="task-card-head"><span class="task-index">{String(index + 1).padStart(2, '0')}</span><div class="task-identity"><strong>{task.name || 'Unnamed task'}</strong><code>{task.id}</code></div>{#if canOperate && !workflowReadOnly}<button class="button quiet compact remove-task" aria-label={'Remove task ' + task.id} onclick={() => removeTask(index)}>Remove</button>{/if}</div>
              <div class="task-fields"><div class="field"><label for={'task-name-' + index}>Task name</label><input id={'task-name-' + index} class="text-input" value={task.name} readonly={workflowReadOnly || !canOperate} oninput={(event) => updateTask(index, { name: event.currentTarget.value })} /></div>
                <div class="field"><label for={'task-id-' + index}>Task ID</label><input id={'task-id-' + index} class="text-input mono" value={task.id} readonly={workflowReadOnly || !canOperate} oninput={(event) => updateTask(index, { id: event.currentTarget.value })} /></div>
                <div class="field full"><label for={'task-script-' + index}>Published script version</label><div class="select-control-wrap"><select id={'task-script-' + index} class="text-input select-control" value={task.script_version_id} disabled={workflowReadOnly || !canOperate || scriptVersions.length === 0} onchange={(event) => updateTask(index, { script_version_id: event.currentTarget.value })}><option value="">Choose a published version</option>{#each scriptVersions as option (option.id)}<option value={option.id}>{option.label} · {option.runtime} · {option.image}</option>{/each}</select><Icon className="select-indicator" name="chevron-down" size="sm" /></div>{#if !scriptVersions.length}<small>No published script versions found. <a href="/scripts" onclick={(event) => { event.preventDefault(); navigate('/scripts'); }}>Open scripts</a> to publish one.</small>{/if}</div>
                <fieldset class="field full dependency-field" disabled={workflowReadOnly || !canOperate}><legend>Depends on</legend>{#if tasks.length < 2}<small>Add another task to connect dependencies.</small>{:else}<div class="dependency-options">{#each tasks as option (option.id)}{#if option.id !== task.id}<label class="check-option"><input type="checkbox" checked={(task.depends_on ?? []).includes(option.id)} onchange={(event) => toggleDependency(index, option.id, event.currentTarget.checked)} /><span>{option.name || option.id}</span></label>{/if}{/each}</div>{/if}</fieldset>
                <fieldset class="field full condition-field" disabled={workflowReadOnly || !canOperate}>
                  <legend>Run condition</legend>
                  <label class="check-option condition-toggle"><input type="checkbox" checked={!!task.condition} disabled={!(task.depends_on ?? []).length} onchange={(event) => {
                    if (event.currentTarget.checked) {
                      const dependency = task.depends_on?.[0] ?? '';
                      updateTaskCondition(index, { ref: { scope: 'task', task: dependency, path: '' }, operator: 'equals', value: null });
                      taskConditionValueText = { ...taskConditionValueText, [task.id]: 'null' };
                    } else updateTaskCondition(index, undefined);
                  }} /><span>Evaluate a dependency output before running this task</span></label>
                  {#if !((task.depends_on ?? []).length)}<small>Add a dependency to configure a condition.</small>{/if}
                  {#if task.condition}
                    <div class="condition-controls">
                      <div class="field"><label for={'task-condition-dependency-' + index}>Dependency output</label><div class="select-control-wrap"><select id={'task-condition-dependency-' + index} class="text-input select-control" value={task.condition.ref.task} onchange={(event) => updateTaskCondition(index, { ...task.condition!, ref: { ...task.condition!.ref, task: event.currentTarget.value } })}><option value="">Choose a dependency</option>{#each task.depends_on ?? [] as dependency (dependency)}<option value={dependency}>{tasks.find((item) => item.id === dependency)?.name || dependency}</option>{/each}</select><Icon className="select-indicator" name="chevron-down" size="sm" /></div></div>
                      <div class="field"><label for={'task-condition-path-' + index}>Output path</label><input id={'task-condition-path-' + index} class="text-input mono" value={task.condition.ref.path} placeholder="result.status" oninput={(event) => updateTaskCondition(index, { ...task.condition!, ref: { ...task.condition!.ref, path: event.currentTarget.value } })} /></div>
                      <div class="field"><label for={'task-condition-operator-' + index}>Operator</label><div class="select-control-wrap"><select id={'task-condition-operator-' + index} class="text-input select-control" value={task.condition.operator} onchange={(event) => updateTaskCondition(index, { ...task.condition!, operator: event.currentTarget.value as WorkflowTaskCondition['operator'] })}><option value="equals">Equals</option><option value="not_equals">Does not equal</option><option value="exists">Exists</option></select><Icon className="select-indicator" name="chevron-down" size="sm" /></div></div>
                      {#if task.condition.operator !== 'exists'}<div class="field full"><label for={'task-condition-value-' + index}>Compare with (JSON value)</label><textarea id={'task-condition-value-' + index} class="code-editor json-editor condition-value" value={taskConditionValueText[task.id] ?? ''} spellcheck="false" oninput={(event) => { taskConditionValueText = { ...taskConditionValueText, [task.id]: event.currentTarget.value }; error = ''; success = ''; validationIssues = []; issues = []; }}></textarea><small>Use any valid JSON value, such as <code>true</code>, <code>"ready"</code>, or <code>3</code>.</small></div>{/if}
                    </div>
                    <p class="condition-help">Conditions are stored in the published workflow version and checked after dependencies succeed. If the condition is false, this task is skipped and its descendants will not run.</p>
                  {/if}
                </fieldset>
                <div class="field full"><label for={'task-inputs-' + index}>Input mapping (JSON object)</label><textarea id={'task-inputs-' + index} class="code-editor json-editor" value={taskInputsText[task.id] ?? '{}'} readonly={workflowReadOnly || !canOperate} spellcheck="false" oninput={(event) => { taskInputsText = { ...taskInputsText, [task.id]: event.currentTarget.value }; error = ''; success = ''; validationIssues = []; issues = []; }}></textarea><small>Use JSON literals or a reference such as {`{"$ref":{"scope":"workflow","path":"region"}}`}. Task output references require that task in Depends on.</small></div>
                <div class="field full"><label for={'task-secrets-' + index}>Secret bindings (JSON object)</label><textarea id={'task-secrets-' + index} class="code-editor json-editor" value={taskSecretsText[task.id] ?? '{}'} readonly={workflowReadOnly || !canOperate} spellcheck="false" oninput={(event) => { taskSecretsText = { ...taskSecretsText, [task.id]: event.currentTarget.value }; error = ''; success = ''; validationIssues = []; issues = []; }}></textarea><small>Map environment names to stored secret references only, for example {`{"API_TOKEN":{"connection_id":"<connection-id>","secret_name":"API_TOKEN"}}`}. Copy the connection ID from <a href="/connections" onclick={(event) => { event.preventDefault(); navigate('/connections'); }}>Connections</a>. Values are never entered here; Core resolves the pinned version and Runner delivers it over TLS.</small></div>
                <div class="task-edge-summary"><span class="eyebrow">Incoming edges</span><span>{(task.depends_on ?? []).length ? (task.depends_on ?? []).join(', ') : 'None, task is eligible at workflow start'}</span></div>
              </div>
            </li>
          {/each}</ol>
        {/if}
      </section>
    {/if}
    {/if}
    {#if validationIssues.length}<section class="validation-panel" role="alert"><h2>Structure needs changes</h2><ul>{#each validationIssues as issue}<li><strong>{issue.task_id ? issue.task_id + ' · ' : ''}{issue.field}:</strong> {issue.message}</li>{/each}</ul></section>{/if}
    {#if issues.length}<section class="validation-panel server-issues" role="alert"><h2>Core rejected publication</h2><ul>{#each issues as issue}<li><strong>{issue.task_id ? issue.task_id + ' · ' : ''}{issue.field}:</strong> {issue.message}</li>{/each}</ul></section>{/if}
    {#if canOperate && workflowDraft && !workflowReadOnly && workflowTab === 'graph'}<div class="workflow-footnote">Save the draft before leaving. Publish revalidates every referenced version on Core.</div>{/if}
  {:else}
    <div class="definition-empty"><h2>{error ? 'Definition could not be loaded' : resource === 'workflow-runs' ? 'Workflow run was not found' : 'Definition was not found'}</h2><p>{error ? 'Retry the request or return to the resource list.' : 'It may have been removed or the API returned an incomplete response.'}</p><div class="definition-actions"><button class="button quiet" onclick={() => navigate(resource === 'scripts' ? '/scripts' : '/workflows')}>Return to {resource === 'scripts' ? 'scripts' : 'workflows'}</button>{#if error}<button class="button primary" onclick={loadRoute}>Try again</button>{/if}</div></div>
  {/if}
</section>
{#if confirmation && confirmationAction}
  <ConfirmDialog
    open={true}
    title={confirmation.title}
    description={confirmation.description}
    resource={confirmation.resource}
    consequence={confirmation.consequence}
    confirmLabel={confirmation.confirmLabel}
    pending={confirmationPending}
    error={confirmationError}
    onconfirm={confirmAction}
    oncancel={cancelConfirmation}
  />
{/if}

<style>
  .task-reconciliation { display: grid; gap: 12px; min-width: 0; margin-top: 14px; border: 1px solid var(--line); border-left: 3px solid var(--warning, #b97820); border-radius: var(--control-radius); background: color-mix(in srgb, var(--surface) 88%, var(--warning, #b97820)); padding: 14px; }
  .task-reconciliation h3 { margin: 0; font-size: 13px; }
  .task-reconciliation p { margin: 5px 0 0; color: var(--muted); font-size: 12px; line-height: 1.5; }
  .reconciliation-fields { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
  .reconciliation-fields .field { min-width: 0; }
  .reconciliation-fields .field.full { grid-column: 1 / -1; }
  .reconciliation-error { color: var(--danger) !important; }
  .reconciliation-submit { display: flex; justify-content: flex-end; }
  @media (max-width: 560px) { .reconciliation-fields { grid-template-columns: minmax(0, 1fr); } .reconciliation-fields .field.full { grid-column: auto; } .reconciliation-submit .button { width: 100%; min-height: 44px; } }
  .rerun-controls { display: flex; align-items: end; gap: 12px; max-width: 680px; }
  .rerun-controls .field { flex: 1; min-width: 0; }
  .rerun-panel .field-hint { margin: 12px 0 0; }
  @media (max-width: 560px) { .rerun-controls { align-items: stretch; flex-direction: column; } }
  .definition-center { width: 100%; }
  .definition-center .page-heading { margin-bottom: 24px; }
  .definition-empty { display: grid; justify-items: start; gap: 10px; max-width: 600px; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 22px; }
  .definition-empty h2 { margin: 0; font-size: 15px; font-weight: 600; }
  .definition-empty p { margin: 0 0 4px; color: var(--muted); line-height: 1.5; }
  .definition-alert { display: flex; align-items: center; justify-content: space-between; gap: 15px; margin: 0 0 14px; border: 1px solid var(--line); border-left: 3px solid var(--accent); border-radius: var(--control-radius); background: var(--surface); padding: 12px 14px; }
  .definition-alert p { margin: 5px 0 0; color: var(--muted); line-height: 1.45; }
  .definition-alert.error { border-left-color: var(--danger); }
  .definition-alert.success { border-left-color: var(--success); color: var(--success); }
  .definition-table-wrap { overflow-x: auto; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); }
  .definition-table { width: 100%; border-collapse: collapse; text-align: left; }
  .definition-table th { height: 38px; color: var(--muted); background: color-mix(in srgb, var(--ink) 3%, var(--surface)); font-size: 11px; font-weight: 500; }
  .definition-table td { height: 54px; border-top: 1px solid var(--line); color: var(--muted); font-size: 12px; }
  .definition-table th, .definition-table td { padding: 6px 14px; }
  .definition-table td:first-child { min-width: 220px; color: var(--ink); }
  .definition-table td:first-child a { display: block; width: fit-content; color: var(--accent); font-weight: 600; text-decoration: none; }
  .definition-table td:first-child a:hover { text-decoration: underline; text-underline-offset: 3px; }
  .workflow-list-controls { display: grid; grid-template-columns: minmax(220px, 1fr) minmax(150px, 190px) minmax(170px, 210px); gap: 9px; margin-bottom: 12px; }
  .workflow-list-controls > label, .workflow-list-controls .select-control-wrap { min-width: 0; }
  .workflow-list-controls .text-input { min-height: 36px; }
  .workflow-table { min-width: 900px; }
  .workflow-table td { height: auto; min-height: 54px; }
  .workflow-table td:last-child { text-align: left; }
  .workflow-description, .workflow-draft-version, .workflow-run-state { display: block; margin-top: 3px; color: var(--muted); font-size: 10px; line-height: 1.35; }
  .workflow-status { color: var(--success); font-size: 11px; }
  .workflow-status.draft { color: var(--warning); }
  .workflow-no-matches { margin-top: 8px; }
  .workflow-detail-toolbar { align-items: center; margin-bottom: 10px; }
  .workflow-title-block { min-width: 0; }
  .workflow-detail-toolbar .definition-actions { gap: 6px; }
  .workflow-detail-toolbar .definition-actions .button { min-height: 34px; padding: 0 10px; font-size: 11px; }
  .workflow-detail-tabs { display: flex; min-width: 0; gap: 18px; overflow-x: auto; margin: 0 0 14px; border-bottom: 1px solid var(--line); }
  .workflow-detail-tabs button { position: relative; flex: 0 0 auto; min-height: 36px; border: 0; background: transparent; padding: 0 2px; color: var(--muted); font: 500 11px/1.3 var(--ui); cursor: pointer; }
  .workflow-detail-tabs button.active { color: var(--ink); }
  .workflow-detail-tabs button.active::after { position: absolute; right: 0; bottom: -1px; left: 0; height: 2px; background: var(--accent); content: ''; }
  .workflow-detail-tabs button:focus-visible { outline: 2px solid var(--focus); outline-offset: 2px; }
  .workflow-overview, .workflow-versions-panel { min-width: 0; }
  .workflow-overview-facts { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 14px; margin: 0 0 16px; border-bottom: 1px solid var(--line); padding: 0 0 14px; }
  .workflow-overview-facts div { display: grid; min-width: 0; gap: 4px; }
  .workflow-overview-facts dt { color: var(--muted); font-size: 10px; }
  .workflow-overview-facts dd { margin: 0; color: var(--ink); font-size: 12px; overflow-wrap: anywhere; }
  .workflow-run-input { max-width: 600px; }
  .workflow-run-input .json-editor { min-height: 84px; }
  .workflow-versions-panel .version-bar { max-width: 660px; }
  .workflow-version-list { display: grid; gap: 0; max-width: 760px; margin: 10px 0 0; padding: 0; list-style: none; }
  .workflow-version-list li { display: grid; grid-template-columns: 52px minmax(75px, .7fr) minmax(140px, 1fr) minmax(65px, auto); gap: 10px; align-items: center; border-top: 1px solid var(--line); padding: 10px 2px; color: var(--muted); font-size: 11px; }
  .workflow-version-list time { overflow-wrap: anywhere; }
  .version-number { color: var(--ink); font-weight: 600; }
  .record-id { display: block; margin-top: 4px; overflow-wrap: anywhere; color: var(--muted); font-size: 10px; }
  .definition-table td:last-child, .definition-table th:last-child { text-align: right; }
  .definition-form { display: grid; gap: 14px; max-width: 1200px; }
  .definition-form.narrow-form { max-width: 700px; }
  .definition-panel { min-width: 0; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 17px; }
  .definition-panel-heading { display: flex; align-items: flex-start; justify-content: space-between; gap: 14px; margin-bottom: 17px; }
  .definition-panel-heading h2 { margin: 0; font-size: 14px; font-weight: 600; }
  .definition-panel-heading p { margin: 4px 0 0; color: var(--muted); font-size: 11px; line-height: 1.5; }
  .form-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 15px 17px; }
  .script-editor-grid { grid-template-columns: minmax(0, 1.45fr) minmax(270px, .9fr); align-items: start; gap: 14px 18px; }
  .script-editor-grid > .script-name-field { grid-column: 1 / -1; grid-row: 1; }
  .script-editor-grid > .script-description-field { grid-column: 1 / -1; grid-row: 2; }
  .script-editor-grid > .script-runtime-field { grid-column: 2; grid-row: 3; }
  .script-editor-grid > .script-source-field { grid-column: 1; grid-row: 3 / span 4; }
  .script-editor-grid > .script-image-field { grid-column: 2; grid-row: 4; }
  .script-editor-grid > .script-parameters-field { grid-column: 2; grid-row: 5; }
  .script-editor-grid > .script-outputs-field { grid-column: 2; grid-row: 6; }
  .script-editor-grid > .script-test-inputs-field { grid-column: 2; grid-row: 7; }
  .script-editor-grid > .script-hash-field { grid-column: 1 / -1; grid-row: 8; }
  .script-editor-grid:not(:has(.script-image-field)) > .script-source-field { grid-row: 3 / span 3; }
  .script-editor-grid:not(:has(.script-image-field)) > .script-parameters-field { grid-row: 4; }
  .script-editor-grid:not(:has(.script-image-field)) > .script-outputs-field { grid-row: 5; }
  .script-editor-grid:has(.script-test-inputs-field) > .script-source-field { grid-row: 3 / span 5; }
  .script-editor-grid:has(.script-image-field):not(:has(.script-test-inputs-field)) > .script-hash-field { grid-row: 7; }
  .script-editor-grid .script-source-field .definition-code { min-height: 430px; }
  .field { display: grid; min-width: 0; align-content: start; gap: 7px; }
  .field.full { grid-column: 1 / -1; }
  .script-editor-grid > .script-name-field, .script-editor-grid > .script-description-field, .script-editor-grid > .script-hash-field { grid-column: 1 / -1; }
  .script-editor-grid > .script-runtime-field, .script-editor-grid > .script-image-field, .script-editor-grid > .script-parameters-field, .script-editor-grid > .script-outputs-field, .script-editor-grid > .script-test-inputs-field { grid-column: 2; }
  .script-editor-grid > .script-source-field { grid-column: 1; }
  .field > label, .version-bar > label { color: var(--ink); font-size: 12px; font-weight: 500; }
  .field small { color: var(--muted); font-size: 11px; line-height: 1.45; }
  .field small a { color: var(--accent); }
  .text-area { height: auto; min-height: 64px; resize: vertical; padding-top: 9px; padding-bottom: 9px; }
  .text-input[readonly], .code-editor[readonly] { opacity: .84; }
  .select-control { appearance: none; padding-right: 36px; }
  .select-control-wrap { position: relative; min-width: 0; }
  .select-control-wrap :global(.select-indicator) { position: absolute; top: 50%; right: 12px; pointer-events: none; color: var(--muted); transform: translateY(-50%); }
  .definition-code { min-height: 250px; }
  .json-editor { min-height: 116px; resize: vertical; font-size: 11px; }
  .definition-actions { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 8px; }
  .definition-detail-heading { display: flex; align-items: center; justify-content: space-between; gap: 18px; margin-bottom: 16px; }
  .definition-detail-heading .record-id { margin: 0; }
  .detail-subtitle { margin: 5px 0 0; color: var(--muted); line-height: 1.45; }
  .version-bar { display: flex; align-items: center; gap: 10px; margin-bottom: 14px; }
  .version-note { color: var(--muted); font-size: 12px; margin: -4px 0 14px; }
  .version-select { width: min(100%, 390px); }
  .read-only-tag, .draft-tag { color: var(--muted); font-size: 11px; }
  .draft-tag { color: var(--warning); }
  .hash-value { overflow-wrap: anywhere; color: var(--muted); font-size: 11px; }
  .graph-panel { padding-bottom: 20px; }
  .dag-preview-shell { min-width: 0; margin: 0 0 14px; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 12px; }
  .dag-preview-heading { display: flex; align-items: start; justify-content: space-between; gap: 12px; }
  .dag-preview-heading strong { font-size: 12px; }
  .dag-preview-heading p { max-width: 650px; margin: 4px 0 0; color: var(--muted); font-size: 11px; line-height: 1.45; }
  .dag-status { flex: 0 0 auto; color: var(--muted); font-size: 10px; }
  .dag-status.invalid { color: var(--warning); }
  .dag-selection { margin: 10px 0 0; color: var(--accent); font-size: 11px; }
  .dag-scroll { overflow-x: auto; margin-top: 12px; padding: 2px 2px 6px; }
  .dag-svg { display: block; max-width: none; overflow: visible; }
  .dag-edge { stroke: var(--line-strong); stroke-width: 1.5; }
  .dag-node { outline: none; }
  .dag-node.dag-interactive { cursor: pointer; }
  .dag-node rect { fill: var(--surface-raised); stroke: var(--line-strong); stroke-width: 1; }
  .dag-node:hover rect, .dag-node:focus rect { stroke: var(--accent); stroke-width: 2; }
  .dag-node.dag-selected rect { fill: var(--accent-soft); stroke: var(--accent); stroke-width: 2; }
  .dag-node-title { fill: var(--ink); font-size: 12px; font-weight: 600; }
  .dag-node-id { fill: var(--muted); font-family: var(--code); font-size: 9px; }
  .task-list { display: grid; gap: 12px; margin: 0; padding: 0; list-style: none; }
  .task-card { position: relative; min-width: 0; border: 1px solid var(--line); border-radius: var(--control-radius); background: color-mix(in srgb, var(--ink) 1.5%, var(--surface)); padding: 13px; }
  .task-card::before { position: absolute; top: -13px; left: 21px; width: 1px; height: 12px; background: var(--line-strong); content: ''; }
  .task-card:first-child::before { display: none; }
  .task-card-head { display: flex; min-height: 30px; align-items: center; gap: 10px; margin-bottom: 12px; }
  .task-index { display: grid; width: 25px; height: 25px; flex: 0 0 25px; place-items: center; border: 1px solid var(--line-strong); border-radius: 3px; color: var(--accent); font-family: var(--code); font-size: 10px; }
  .task-identity { display: grid; min-width: 0; gap: 3px; flex: 1; }
  .task-identity strong { overflow: hidden; color: var(--ink); font-size: 12px; font-weight: 600; text-overflow: ellipsis; white-space: nowrap; }
  .task-identity code { color: var(--muted); font-size: 10px; overflow-wrap: anywhere; }
  .task-fields { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px 15px; padding-left: 35px; }
  .dependency-field { min-width: 0; margin: 0; border: 0; padding: 0; }
  .dependency-field legend { margin-bottom: 7px; color: var(--ink); font-size: 12px; font-weight: 500; }
  .condition-field { min-width: 0; margin: 0; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 11px; }
  .condition-field legend { padding: 0 5px; color: var(--ink); font-size: 12px; font-weight: 500; }
  .condition-toggle { width: fit-content; }
  .condition-controls { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 11px; margin-top: 10px; }
  .condition-controls .field.full { grid-column: 1 / -1; }
  .condition-value { min-height: 76px; }
  .condition-help { margin: 10px 0 0; color: var(--muted); font-size: 11px; line-height: 1.55; }
  .dependency-options { display: flex; flex-wrap: wrap; gap: 6px; }
  .check-option { display: inline-flex; min-height: 32px; align-items: center; gap: 7px; border: 1px solid var(--line); border-radius: 3px; background: var(--surface); padding: 0 9px; color: var(--muted); font-size: 11px; cursor: pointer; }
  .check-option:has(input:checked) { border-color: var(--accent); color: var(--accent); background: var(--accent-soft); }
  .check-option input { width: 14px; height: 14px; margin: 0; accent-color: var(--accent); }
  .task-edge-summary { display: grid; grid-column: 1 / -1; gap: 4px; border-top: 1px solid var(--line); padding-top: 9px; color: var(--muted); font-size: 11px; overflow-wrap: anywhere; }
  .graph-empty { border: 1px dashed var(--line-strong); padding: 20px; color: var(--muted); text-align: center; }
  .validation-panel { margin-top: 14px; border: 1px solid color-mix(in srgb, var(--warning) 42%, var(--line)); border-left: 3px solid var(--warning); border-radius: var(--control-radius); background: var(--surface); padding: 14px 16px; }
  .validation-panel h2 { margin: 0; color: var(--warning); font-size: 13px; }
  .validation-panel ul { display: grid; gap: 6px; margin: 10px 0 0; padding-left: 18px; color: var(--muted); font-size: 11px; line-height: 1.5; }
  .validation-panel strong { color: var(--ink); }
  .server-issues { border-left-color: var(--danger); }
  .server-issues h2 { color: var(--danger); }
  .workflow-footnote { margin-top: 12px; color: var(--muted); font-size: 11px; }
  .run-summary { display: grid; grid-template-columns: 1.3fr 1fr 1fr; gap: 14px; margin-bottom: 14px; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 15px; }
  .run-summary > div { display: grid; align-content: start; gap: 8px; }
  .schedule-run-context { margin-bottom: 14px; }
  .schedule-run-context .definition-panel-heading { margin-bottom: 12px; }
  .schedule-run-meta { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 2fr); gap: 12px 18px; margin: 0; }
  .schedule-run-meta > div { display: grid; min-width: 0; align-content: start; gap: 5px; }
  .schedule-run-meta dt { color: var(--muted); font-size: 10px; }
  .schedule-run-meta dd { display: flex; min-width: 0; flex-wrap: wrap; align-items: baseline; gap: 5px 8px; margin: 0; font-size: 12px; overflow-wrap: anywhere; }
  .schedule-run-meta time { overflow-wrap: anywhere; }
  .schedule-run-meta .data-interval dd > span { color: var(--muted); }
  .run-error { margin: 0 0 14px; border: 1px solid color-mix(in srgb, var(--danger) 35%, var(--line)); border-left: 3px solid var(--danger); border-radius: var(--control-radius); background: var(--surface); padding: 12px 14px; }
  .run-error h2, .run-error h3 { margin: 0; color: var(--danger); font-size: 12px; }
  .run-error pre, .task-logs pre { overflow: auto; max-height: 220px; margin: 8px 0 0; color: var(--ink); font: 11px/1.6 var(--code); white-space: pre-wrap; overflow-wrap: anywhere; }
  .run-task-panel { margin-top: 12px; }
  .run-identifiers { display: grid; min-width: 0; gap: 5px; }
  .run-identifiers > div { display: grid; min-width: 0; gap: 2px; }
  .run-identifiers .eyebrow, .run-id-line .eyebrow { color: var(--muted); font-size: 9px; }
  .run-detail-heading .detail-subtitle { margin: 0; font-size: 11px; }
  .run-task-panel .definition-panel-heading { align-items: center; margin-bottom: 13px; }
  .run-task-panel .definition-panel-heading h2 { margin: 0; }
  .task-count { color: var(--muted); font: 11px/1.4 var(--ui); white-space: nowrap; }
  .run-task-list { gap: 0; }
  .run-task-list .task-card { border: 0; border-top: 1px solid var(--line); border-radius: 0; background: transparent; padding: 13px 0; }
  .run-task-list .task-card:first-child { border-top: 0; padding-top: 0; }
  .run-task-list .task-card::before { display: none; }
  .run-task-list .task-card-head { display: grid; grid-template-columns: minmax(0, 1fr) auto; align-items: center; gap: 10px; }
  .run-task-list .task-identity { gap: 3px; }
  .run-task-list .task-identity strong { white-space: normal; overflow-wrap: anywhere; line-height: 1.4; }
  .run-id-line { display: grid; min-width: 0; gap: 1px; }
  .task-run-identifiers { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 230px), 1fr)); gap: 7px 14px; margin: 0 0 10px; }
  .run-attempt-pending { align-self: end; color: var(--muted); font-size: 10px; }
  .run-task-list .state-text { justify-self: end; white-space: nowrap; }
  .task-run-actions { display: flex; align-items: center; justify-content: flex-end; gap: 8px; flex-wrap: wrap; min-width: 0; }
  .task-run-meta { display: grid; grid-template-columns: repeat(auto-fit, minmax(112px, 1fr)); gap: 10px 14px; margin: 0; border-top: 1px solid var(--line); padding: 10px 0 0; color: var(--muted); font-size: 10px; }
  .task-run-meta > div { min-width: 0; }
  .task-run-meta dt { margin: 0 0 3px; color: var(--muted); font-size: 9px; }
  .task-run-meta dd { margin: 0; color: var(--ink); overflow-wrap: anywhere; line-height: 1.4; }
  .compact-error { margin: 12px 0 0; padding: 10px; }
  .task-logs { margin: 12px 0 0; border-top: 1px solid var(--line); padding-top: 9px; }
  .task-logs summary { display: inline-flex; min-height: 32px; align-items: center; gap: 5px; color: var(--accent); font-size: 11px; cursor: pointer; list-style: none; }
  .task-logs summary::-webkit-details-marker { display: none; }
  @media (max-width: 760px) {
    .definition-detail-heading { align-items: flex-start; flex-direction: column; }
    .definition-detail-heading .definition-actions { width: 100%; justify-content: flex-start; }
    .version-bar { align-items: flex-start; flex-direction: column; }
    .version-select { width: 100%; }
    .workflow-detail-toolbar { align-items: flex-start; }
    .workflow-detail-toolbar .definition-actions { justify-content: flex-start; }
    .workflow-overview-facts { gap: 10px; }
    .run-summary { grid-template-columns: repeat(2, minmax(0, 1fr)); }
    .schedule-run-meta { grid-template-columns: minmax(0, 1fr); }
  }
  @media (max-width: 560px) {
    .definition-center .page-heading { gap: 12px; }
    .definition-center .page-heading > .button { width: 100%; }
    .definition-table-wrap { overflow: visible; border: 0; background: transparent; }
    .definition-table, .definition-table tbody, .definition-table tr, .definition-table td { display: block; width: 100%; }
    .definition-table thead { position: absolute; width: 1px; height: 1px; overflow: hidden; clip: rect(0,0,0,0); clip-path: inset(50%); white-space: nowrap; }
    .definition-table tbody { display: grid; gap: 8px; }
    .definition-table tr { border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 8px 11px; }
    .definition-table td { display: flex; min-height: 34px; align-items: center; justify-content: space-between; gap: 12px; border: 0; padding: 5px 0; text-align: right; overflow-wrap: anywhere; }
    .definition-table td:first-child { display: block; border-bottom: 1px solid var(--line); text-align: left; }
    .definition-table td:first-child a { width: auto; }
    .workflow-list-controls { grid-template-columns: minmax(0, 1fr) minmax(0, 1fr); }
    .workflow-list-controls .workflow-search { grid-column: 1 / -1; }
    .workflow-table { min-width: 0; }
    .workflow-table, .workflow-table tbody, .workflow-table tr, .workflow-table td { display: block; width: 100%; }
    .workflow-table thead { position: absolute; width: 1px; height: 1px; overflow: hidden; clip: rect(0,0,0,0); clip-path: inset(50%); white-space: nowrap; }
    .workflow-table tbody { display: grid; gap: 8px; }
    .workflow-table tr { border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 8px 11px; }
    .workflow-table td { display: flex; min-height: 30px; align-items: baseline; justify-content: space-between; gap: 12px; border: 0; padding: 4px 0; text-align: right; overflow-wrap: anywhere; }
    .workflow-table td::before { flex: 0 0 auto; color: var(--muted); font-size: 10px; content: attr(data-label); }
    .workflow-table td:first-child { display: block; border-bottom: 1px solid var(--line); text-align: left; }
    .workflow-table td:first-child::before { display: none; }
    .workflow-table td:first-child a { width: fit-content; }
    .workflow-table td:last-child { text-align: right; }
    .workflow-description { text-align: left; }
    .workflow-detail-toolbar .definition-actions { width: 100%; }
    .workflow-detail-toolbar .definition-actions .button { flex: 0 1 auto; }
    .workflow-overview-facts { grid-template-columns: minmax(0, 1fr); gap: 8px; }
    .workflow-overview-facts div { grid-template-columns: minmax(105px, .7fr) minmax(0, 1fr); align-items: baseline; }
    .workflow-version-list li { grid-template-columns: 46px minmax(55px, .6fr) minmax(0, 1fr); gap: 7px; }
    .workflow-version-list li span:last-child { grid-column: 3; }
    .definition-table td::before { color: var(--muted); font-size: 10px; content: attr(data-label); }
    .definition-table td:nth-child(2)::before { content: 'Description'; }
    .definition-table td:nth-child(3)::before { content: 'Updated'; }
    .definition-table td:first-child::before { content: none; }
    .definition-table td:last-child { justify-content: flex-end; }
    .definition-table td:last-child::before { content: none; }
    .definition-table.workflow-table td::before { content: attr(data-label); }
    .definition-table.workflow-table td:last-child::before { display: block; content: attr(data-label); }
    .definition-panel { padding: 13px; }
    .form-grid { grid-template-columns: minmax(0, 1fr); gap: 13px; }
    .field.full { grid-column: 1; }
    .script-editor-grid { grid-template-columns: minmax(0, 1fr); }
    .script-editor-grid > .script-name-field, .script-editor-grid > .script-description-field, .script-editor-grid > .script-runtime-field, .script-editor-grid > .script-image-field, .script-editor-grid > .script-source-field, .script-editor-grid > .script-parameters-field, .script-editor-grid > .script-outputs-field, .script-editor-grid > .script-test-inputs-field, .script-editor-grid > .script-hash-field { grid-column: 1; grid-row: auto; }
    .script-editor-grid:not(:has(.script-image-field)) > .script-source-field, .script-editor-grid:has(.script-image-field) > .script-source-field, .script-editor-grid:not(:has(.script-image-field)) > .script-parameters-field, .script-editor-grid:not(:has(.script-image-field)) > .script-outputs-field, .script-editor-grid:has(.script-test-inputs-field) > .script-source-field, .script-editor-grid:has(.script-image-field):not(:has(.script-test-inputs-field)) > .script-hash-field { grid-row: auto; }
    .script-editor-grid .script-source-field .definition-code { min-height: 230px; }
    .definition-code { min-height: 230px; }
    .json-editor { min-height: 100px; }
    .definition-actions { width: 100%; }
    .definition-actions .button { min-height: 44px; flex: 1; }
    .task-card { padding: 11px; }
    .task-fields { grid-template-columns: minmax(0, 1fr); gap: 12px; padding-left: 0; }
    .task-edge-summary { grid-column: 1; }
    .condition-controls { grid-template-columns: minmax(0, 1fr); }
    .condition-controls .field.full { grid-column: 1; }
    .task-card-head { align-items: flex-start; }
    .remove-task { min-height: 44px; }
    .check-option { min-height: 44px; }
    .run-summary { grid-template-columns: minmax(0, 1fr); }
    .run-task-list .task-card-head { grid-template-columns: minmax(0, 1fr) auto; align-items: start; gap: 7px; }
    .run-task-list .task-identity { grid-column: 1; }
    .run-task-list .state-text { grid-column: 2; grid-row: 1; justify-self: end; }
    .task-run-identifiers { grid-template-columns: minmax(0, 1fr); gap: 5px; }
    .task-run-meta { grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px 12px; }
  }
</style>
