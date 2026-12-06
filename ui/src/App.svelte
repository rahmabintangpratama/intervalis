<script lang="ts">
  import { onMount } from 'svelte';
  import { ApiError, IntervalisApi, type ResourceStatus, type RunRecord, type SessionUser, type WorkspaceRecord } from './lib/api';
  import { elapsed, logText, stateLabel, timeLabel } from './lib/format';
  import Definitions from './Definitions.svelte';
  import Schedules from './Schedules.svelte';
  import Users from './Users.svelte';
  import WorkspaceMembers from './WorkspaceMembers.svelte';
  import WorkspaceSettings from './WorkspaceSettings.svelte';
  import WorkspaceAudit from './WorkspaceAudit.svelte';
  import Connections from './Connections.svelte';
  import ConfirmDialog from './ConfirmDialog.svelte';
  import Icon from './lib/Icon.svelte';
  import VisibilityInput from './VisibilityInput.svelte';
  import AttemptArtifacts from './AttemptArtifacts.svelte';
  import Retention from './Retention.svelte';
  import Runners from './Runners.svelte';
  import RuntimeProfiles from './RuntimeProfiles.svelte';
  import Resources from './Resources.svelte';
  import Usage from './Usage.svelte';
  import WorkflowRunHistory from './WorkflowRunHistory.svelte';

  const api = new IntervalisApi();
  let path = window.location.pathname.replace(/\/$/, '') || '/runs';
  type AuthState = 'checking' | 'setup' | 'login' | 'authenticated' | 'error';
  let authState: AuthState = 'checking';
  let identity: SessionUser | null = null;
  let authRevision = 0;
  let authEmail = '';
  let setupToken = '';
  let authPassword = '';
  let authPasswordConfirm = '';
  let authError = '';
  let authSaving = false;
  let workspaces: WorkspaceRecord[] = [];
  let selectedWorkspaceID = '';
  let workspaceLoading = false;
  let workspaceError = '';
  let workspaceCreateOpen = false;
  let workspaceMembersOpen = false;
  let workspaceName = '';
  let workspaceSaving = false;
  let workspaceRevision = 0;
  let isDark = false;
  let runs: RunRecord[] = [];
  let resourceStatus: ResourceStatus | null = null;
  let resourceStatusError = '';
  let resourceStatusLoading = false;
  let nextRunCursor: string | null = null;
  let loadingMore = false;
  let allowedImages: string[] = [];
  let runtimeError = '';
  let coreReachable: boolean | null = null;
  let selectedRun: RunRecord | null = null;
  let loading = false;
  let listError = '';
  let detailError = '';
  let saving = false;
  let createError = '';
  let mobileMenuOpen = false;
  let copied = '';
  let cancelDialogOpen = false;
  let cancelPending = false;
  let cancelError = '';
  let script = 'print("Intervalis task started")\n';
  let image = '';
  let timeoutSeconds = 300;
  let unlimitedDuration = false;
  let refreshTimer: ReturnType<typeof setInterval> | undefined;
  let healthTimer: ReturnType<typeof setInterval> | undefined;
  let healthRequestPending = false;

  $: runId = path.startsWith('/runs/') && path !== '/runs/new' ? decodeURIComponent(path.slice(6)) : '';
  $: activeView = path.startsWith('/admin/usage') ? 'usage' : path.startsWith('/admin/retention') ? 'retention' : path.startsWith('/admin/resources') ? 'resources' : path.startsWith('/admin/users') ? 'users' : path.startsWith('/admin/runners') ? 'runners' : path.startsWith('/admin/runtime-profiles') ? 'runtime-profiles' : path === '/workspace/settings' ? 'workspace-settings' : path === '/workspace/audit' ? 'audit' : path.startsWith('/connections') ? 'connections' : path === '/workflow-runs' ? 'workflow-run-history' : path.startsWith('/schedules') ? 'schedules' : path.startsWith('/scripts') || path.startsWith('/workflows') || path.startsWith('/workflow-runs/') ? 'definitions' : runId ? 'detail' : path === '/runs/new' ? 'new' : 'runs';
  $: activeWorkspaceRole = workspaces.find((item) => item.id === selectedWorkspaceID)?.role ?? '';
  $: canOperate = activeWorkspaceRole === 'owner' || activeWorkspaceRole === 'editor';
  $: canRequestUnlimited = identity?.role === 'admin';
  $: title = authState === 'setup' ? 'Initial setup' : authState === 'login' ? 'Sign in' : authState === 'error' ? 'Core unavailable' : activeView === 'usage' ? 'Usage' : activeView === 'workflow-run-history' ? 'Workflow runs' : activeView === 'workspace-settings' ? 'Workspace settings' : activeView === 'resources' ? 'Resource policy' : activeView === 'retention' ? 'Retention' : activeView === 'users' ? 'Users and access' : activeView === 'runners' ? 'Runners' : activeView === 'runtime-profiles' ? 'Runtime profiles' : activeView === 'audit' ? 'Audit history' : activeView === 'connections' ? 'Connections' : path.startsWith('/schedules') ? (path.endsWith('/new') ? 'New schedule' : path === '/schedules' ? 'Schedules' : 'Schedule details') : path.startsWith('/workflow-runs/') ? 'Workflow run' : activeView === 'definitions' ? (path.endsWith('/new') ? (path.startsWith('/scripts') ? 'New script' : 'New workflow') : path.startsWith('/scripts') ? 'Scripts' : 'Workflows') : activeView === 'new' ? 'New execution' : activeView === 'detail' ? 'Execution detail' : 'Runs';
  onMount(() => {
    isDark = localStorage.getItem('intervalis-theme') === 'dark';
    applyTheme();
    const onPopState = () => { path = window.location.pathname.replace(/\/$/, '') || '/runs'; if (authState === 'authenticated') void loadCurrentRoute(); };
    window.addEventListener('popstate', onPopState);
    document.addEventListener('visibilitychange', onVisibilityChange);
    void initializeAuth();
    return () => {
      window.removeEventListener('popstate', onPopState);
      document.removeEventListener('visibilitychange', onVisibilityChange);
      if (refreshTimer) clearInterval(refreshTimer);
      if (healthTimer) clearInterval(healthTimer);
    };
  });

  function stopHealthPolling() {
    if (healthTimer) clearInterval(healthTimer);
    healthTimer = undefined;
  }

  function startHealthPolling() {
    stopHealthPolling();
    if (authState !== 'authenticated' || document.hidden) return;
    void refreshHealth();
    healthTimer = setInterval(() => void refreshHealth(), 30000);
  }

  function onVisibilityChange() {
    if (document.hidden) {
      stopHealthPolling();
      if (refreshTimer) clearInterval(refreshTimer);
      refreshTimer = undefined;
      return;
    }
    startHealthPolling();
    if (authState === 'authenticated' && runId) void loadRun(runId);
  }

  async function refreshHealth() {
    if (document.hidden || authState !== 'authenticated' || healthRequestPending) return;
    healthRequestPending = true;
    try { await api.checkHealth(); coreReachable = true; }
    catch { coreReachable = false; }
    finally { healthRequestPending = false; }
  }

  async function initializeAuth() {
    authState = 'checking';
    authError = '';
    try {
      const status = await api.getAuthStatus();
      if (status.setup_required) {
        authState = 'setup';
        return;
      }
      try {
        identity = await api.getCurrentUser();
        authState = 'authenticated';
        authRevision += 1;
        startHealthPolling();
        await loadWorkspaces();
        await refreshRuntimeImages();
        await loadCurrentRoute();
      } catch (value) {
        if (value instanceof ApiError && value.status === 401) {
          identity = null;
          authState = 'login';
        } else throw value;
      }
    } catch (value) {
      authState = 'error';
      authError = errorMessage(value);
    }
  }

  async function loadCurrentRoute() {
    if (refreshTimer) { clearInterval(refreshTimer); refreshTimer = undefined; }
    listError = '';
    detailError = '';
    const current = window.location.pathname.replace(/\/$/, '') || '/runs';
    path = current;
    if (!selectedWorkspaceID) {
      selectedRun = null;
      runs = [];
      return;
    }
    if (current.startsWith('/runs/') && current !== '/runs/new') await loadRun(decodeURIComponent(current.slice(6)));
    else if (current === '/runs') await refreshRuns();
    else selectedRun = null;
  }

  function applyTheme() {
    document.documentElement.dataset.theme = isDark ? 'dark' : 'light';
    localStorage.setItem('intervalis-theme', isDark ? 'dark' : 'light');
  }

  function toggleTheme() { isDark = !isDark; applyTheme(); }
  function expireSession() {
    stopHealthPolling();
    if (refreshTimer) clearInterval(refreshTimer);
    refreshTimer = undefined;
    identity = null;
    authState = 'login';
    authError = 'Your session has expired. Sign in to continue.';
    authRevision += 1;
  }

  function navigate(next: string) {
    if (!selectedWorkspaceID) return;
    if (next !== path) history.pushState({}, '', next);
    path = next;
    mobileMenuOpen = false;
    listError = '';
    detailError = '';
    if (refreshTimer) clearInterval(refreshTimer);
    if (next === '/runs') void refreshRuns();
    else if (next.startsWith('/runs/') && next !== '/runs/new') void loadRun(decodeURIComponent(next.slice(6)));
    else selectedRun = null;
  }

  async function loadWorkspaces() {
    workspaceLoading = true;
    workspaceError = '';
    try {
      workspaces = await api.listWorkspaces();
      const storedID = typeof localStorage !== 'undefined' ? localStorage.getItem('intervalis-workspace-id') : null;
      const selected = workspaces.find((item) => item.id === storedID) ?? workspaces[0];
      selectedWorkspaceID = selected?.id ?? '';
      api.setSelectedWorkspace(selectedWorkspaceID || null);
      workspaceRevision += 1;
    } catch (value) {
      workspaces = [];
      selectedWorkspaceID = '';
      api.setSelectedWorkspace(null);
      workspaceError = errorMessage(value);
      if (value instanceof ApiError && value.status === 401) expireSession();
    } finally { workspaceLoading = false; }
  }

  async function selectWorkspace(event: Event) {
    const id = (event.currentTarget as HTMLSelectElement).value;
    if (!workspaces.some((item) => item.id === id) || id === selectedWorkspaceID) return;
    selectedWorkspaceID = id;
    workspaceMembersOpen = false;
    api.setSelectedWorkspace(id);
    workspaceRevision += 1;
    runs = [];
    selectedRun = null;
    resourceStatus = null;
    resourceStatusError = '';
    await loadCurrentRoute();
  }

  async function createWorkspace(event: SubmitEvent) {
    event.preventDefault();
    if (workspaceSaving) return;
    const name = workspaceName.trim();
    if (!name || name.length > 120) {
      workspaceError = 'Workspace name must contain 1 to 120 characters.';
      return;
    }
    workspaceSaving = true;
    workspaceError = '';
    try {
      const workspace = await api.createWorkspace(name);
      workspaces = [...workspaces, workspace].sort((left, right) => left.name.localeCompare(right.name));
      workspaceName = '';
      workspaceCreateOpen = false;
      selectedWorkspaceID = workspace.id;
      api.setSelectedWorkspace(workspace.id);
      workspaceRevision += 1;
      runs = [];
      selectedRun = null;
      await loadCurrentRoute();
    } catch (value) {
      workspaceError = errorMessage(value);
      if (value instanceof ApiError && value.status === 401) expireSession();
    } finally { workspaceSaving = false; }
  }

  async function workspaceDeleted(workspaceID: string) {
    workspaces = workspaces.filter((item) => item.id !== workspaceID);
    const next = workspaces[0];
    selectedWorkspaceID = next?.id ?? '';
    api.setSelectedWorkspace(next?.id ?? null);
    workspaceMembersOpen = false;
    workspaceRevision += 1;
    runs = [];
    selectedRun = null;
    resourceStatus = null;
    resourceStatusError = '';
    path = '/runs';
    history.replaceState({}, '', '/runs');
    await loadCurrentRoute();
  }

  function follow(event: MouseEvent, destination: string) {
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    navigate(destination);
  }

  async function refreshRuns() {
    loading = true;
    listError = '';
    try {
      const page = await api.listRuns();
      runs = page.items;
      nextRunCursor = page.nextCursor;
      void refreshResourceStatus();
    }
    catch (error) {
      listError = errorMessage(error);
      if (error instanceof ApiError && error.status === 401) expireSession();
    } finally { loading = false; }
  }

  async function refreshResourceStatus() {
    if (resourceStatusLoading) return;
    resourceStatusLoading = true;
    resourceStatusError = '';
    try { resourceStatus = await api.getResourceStatus(); }
    catch (error) {
      resourceStatusError = errorMessage(error);
      if (error instanceof ApiError && error.status === 401) expireSession();
    } finally {
      resourceStatusLoading = false;
    }
  }

  function resourceBytes(value?: number) {
    if (typeof value !== 'number' || !Number.isFinite(value) || value < 0) return 'Unavailable';
    if (value >= 1024 ** 3) return `${(value / 1024 ** 3).toFixed(1)} GiB`;
    return `${Math.round(value / 1024 ** 2)} MiB`;
  }

  async function loadMoreRuns() {
    if (!nextRunCursor || loadingMore) return;
    loadingMore = true;
    try {
      const page = await api.listRuns(nextRunCursor);
      const existing = new Set(runs.map((run) => run.id));
      runs = [...runs, ...page.items.filter((run) => !existing.has(run.id))];
      nextRunCursor = page.nextCursor;
    } catch (error) {
      listError = errorMessage(error);
    } finally { loadingMore = false; }
  }

  async function refreshRuntimeImages() {
    runtimeError = '';
    try {
      const result = await api.listRuntimeImages();
      allowedImages = result.items;
      if (!allowedImages.includes(image)) image = allowedImages[0] ?? '';
    } catch (error) {
      allowedImages = [];
      runtimeError = errorMessage(error);
    }
  }

  async function loadRun(id: string) {
    if (refreshTimer) clearInterval(refreshTimer);
    refreshTimer = undefined;
    selectedRun = null;
    detailError = '';
    try {
      selectedRun = await api.getRun(id);
      if (!document.hidden && ['queued', 'starting', 'running', 'cancel_requested'].includes(selectedRun.state)) {
        refreshTimer = setInterval(async () => {
          if (document.hidden) return;
          try {
            const updated = await api.getRun(id);
            selectedRun = updated;
            if (!['queued', 'starting', 'running', 'cancel_requested'].includes(updated.state) && refreshTimer) {
              clearInterval(refreshTimer);
              refreshTimer = undefined;
            }
          } catch (error) { detailError = errorMessage(error); }
        }, 5000);
      }
    } catch (error) {
      detailError = errorMessage(error);
      if (error instanceof ApiError && error.status === 401) expireSession();
    }
  }

  async function requestRunCancellation() {
    if (!selectedRun || cancelPending) return;
    cancelPending = true;
    cancelError = '';
    const id = selectedRun.id;
    try {
      await api.cancelRun(id);
      cancelDialogOpen = false;
      await loadRun(id);
    } catch (error) {
      cancelError = errorMessage(error);
      if (error instanceof ApiError && error.status === 401) expireSession();
    } finally { cancelPending = false; }
  }

  function errorMessage(error: unknown) { return error instanceof Error ? error.message : 'An unexpected error occurred.'; }
  function runEnd(run: RunRecord) { return run.finished_at ?? run.completed_at; }

  async function createRun(event: SubmitEvent) {
    event.preventDefault();
    createError = '';
    if (!script.trim()) { createError = 'Script source is required.'; return; }
    if (!image || !allowedImages.includes(image)) { createError = 'Choose an approved runtime image.'; return; }
    if (!unlimitedDuration && (!Number.isInteger(timeoutSeconds) || timeoutSeconds < 1 || timeoutSeconds > 3600)) {
      createError = 'Timeout must be between 1 and 3600 seconds.';
      return;
    }
    saving = true;
    try {
      const result = await api.createRun({ image, script, timeout_seconds: unlimitedDuration ? 0 : timeoutSeconds, unlimited_duration: unlimitedDuration });
      navigate('/runs/' + encodeURIComponent(result.id));
    } catch (error) {
      createError = errorMessage(error);
      if (error instanceof ApiError && error.status === 401) expireSession();
    } finally { saving = false; }
  }

  async function submitAuth(event: SubmitEvent) {
    event.preventDefault();
    if (authSaving) return;
    authSaving = true;
    authError = '';
    const settingUp = authState === 'setup';
    if (settingUp && authPassword !== authPasswordConfirm) {
      authError = 'Passwords do not match.';
      authSaving = false;
      return;
    }
    try {
      if (settingUp) await api.setup(authEmail.trim(), authPassword, setupToken);
      else await api.login(authEmail.trim(), authPassword);
      identity = await api.getCurrentUser();
      authState = 'authenticated';
      authRevision += 1;
      startHealthPolling();
      await loadWorkspaces();
      authPassword = '';
      authPasswordConfirm = '';
      setupToken = '';
      await refreshRuntimeImages();
      await loadCurrentRoute();
    } catch (value) {
      if (settingUp && value instanceof ApiError && value.status === 409) {
        authState = 'login';
        authError = 'An administrator has already been configured. Sign in to continue.';
      } else authError = errorMessage(value);
    } finally { authSaving = false; }
  }

  async function signOut() {
    try {
      await api.logout();
      stopHealthPolling();
      if (refreshTimer) clearInterval(refreshTimer);
      refreshTimer = undefined;
      identity = null;
      authState = 'login';
      authRevision += 1;
      runs = [];
      selectedRun = null;
      workspaces = [];
      selectedWorkspaceID = '';
      api.setSelectedWorkspace(null);
      path = '/runs';
      history.replaceState({}, '', '/runs');
      authError = '';
    } catch (value) {
      listError = 'Could not sign out: ' + errorMessage(value);
    }
  }

  async function copyText(value: string, label: string) {
    try {
      await navigator.clipboard.writeText(value);
      copied = label;
    } catch { copied = 'Clipboard unavailable'; }
    setTimeout(() => copied = '', 1600);
  }
</script>

<svelte:head>
  <title>{title} | Intervalis</title>
  <meta name="theme-color" content={isDark ? '#141719' : '#f5f6f7'} />
</svelte:head>
{#if authState === 'checking'}
  <main class="auth-page" id="main-content"><div class="auth-wait" role="status"><span class="spinner" aria-hidden="true"></span><span>Checking access…</span></div></main>
{:else if authState === 'setup' || authState === 'login' || authState === 'error'}
  <main class="auth-page" id="main-content">
    <div class="auth-topline"><a class="brand" href="/runs" aria-label="Intervalis"><span class="brand-mark" aria-hidden="true"><i></i><i></i><i></i></span><span>Intervalis</span></a><button class="theme-button" onclick={toggleTheme}><span>{isDark ? 'Light theme' : 'Dark theme'}</span><Icon name={isDark ? 'sun' : 'moon'} size="sm" /></button></div>
    <section class="auth-panel" aria-labelledby="auth-title">
      <p class="eyebrow">{authState === 'setup' ? 'Initial setup' : authState === 'error' ? 'Core connection' : 'Account access'}</p>
      <h1 id="auth-title">{authState === 'setup' ? 'Create the first administrator' : authState === 'error' ? 'Core is unavailable' : 'Sign in to Intervalis'}</h1>
      <p class="auth-description">{authState === 'setup' ? 'Create the administrator account for this instance.' : authState === 'error' ? 'Check that Core is running, then try again.' : 'Sign in with your account to access this instance.'}</p>
      {#if authState === 'error'}
        <div class="auth-error" role="alert">{authError}</div>
        <button class="button primary auth-submit" onclick={initializeAuth}>Retry connection</button>
      {:else}
        <form class="auth-form" onsubmit={submitAuth}>
          <div class="field"><label for="auth-email">Email</label><input id="auth-email" class="text-input" type="email" bind:value={authEmail} autocomplete="username" maxlength="320" required /></div>
          {#if authState === 'setup'}
            <div class="field"><label for="setup-token">Setup token</label><VisibilityInput id="setup-token" ariaLabel="setup token" bind:value={setupToken} autocomplete="off" required /><small>Enter the one-time token provided in this deployment's environment.</small></div>
          {/if}
          <div class="field"><label for="auth-password">Password</label><VisibilityInput id="auth-password" ariaLabel="password" bind:value={authPassword} autocomplete={authState === 'setup' ? 'new-password' : 'current-password'} minlength={authState === 'setup' ? 12 : undefined} required /></div>
          {#if authState === 'setup'}
            <div class="field"><label for="auth-password-confirm">Confirm password</label><VisibilityInput id="auth-password-confirm" ariaLabel="password confirmation" bind:value={authPasswordConfirm} autocomplete="new-password" minlength={12} required /><small>Use at least 12 characters.</small></div>
          {/if}
          {#if authError}<div class="auth-error" role="alert">{authError}</div>{/if}
          <button class="button primary auth-submit" type="submit" disabled={authSaving}>{authSaving ? (authState === 'setup' ? 'Creating account…' : 'Signing in…') : authState === 'setup' ? 'Create administrator' : 'Sign in'}</button>
        </form>
      {/if}
    </section>
    <p class="auth-footer">Self-hosted instance · Session expires after 12 hours</p>
  </main>
{:else}
<div class="app-shell" class:mobile-menu-open={mobileMenuOpen}>
  <aside class="sidebar" aria-label="Main navigation">
    <a class="brand" href="/runs" onclick={(event) => follow(event, '/runs')} aria-label="Intervalis runs">
      <span class="brand-mark" aria-hidden="true"><i></i><i></i><i></i></span><span>Intervalis</span>
    </a>
    <div class="workspace-select">
      <span class="workspace-label">Workspace</span>
      <div class="workspace-value">{workspaces.find((item) => item.id === selectedWorkspaceID)?.name ?? (workspaceLoading ? 'Loading workspaces…' : 'No workspace selected')}</div>
      {#if workspaces.find((item) => item.id === selectedWorkspaceID)}<small>{workspaces.find((item) => item.id === selectedWorkspaceID)?.role} access</small>{/if}
    </div>
    <nav class="primary-nav">
      <p class="nav-group-label">Execution</p>
      <a href="/runs" class:active={activeView === 'runs' || activeView === 'detail'} aria-current={activeView === 'runs' || activeView === 'detail' ? 'page' : undefined} onclick={(event) => follow(event, '/runs')}><span class="nav-indicator" aria-hidden="true"></span>Runs</a>
      <a href="/workflow-runs" class:active={activeView === 'workflow-run-history'} aria-current={activeView === 'workflow-run-history' ? 'page' : undefined} onclick={(event) => follow(event, '/workflow-runs')}><span class="nav-indicator" aria-hidden="true"></span>Workflow runs</a>
      {#if canOperate}<a href="/runs/new" class:active={activeView === 'new'} aria-current={activeView === 'new' ? 'page' : undefined} onclick={(event) => follow(event, '/runs/new')}><span class="nav-indicator" aria-hidden="true"></span>New execution</a>{/if}
      <p class="nav-group-label definition-nav-label">Definitions</p>
      <a href="/workflows" class:active={path.startsWith('/workflows')} aria-current={path.startsWith('/workflows') ? 'page' : undefined} onclick={(event) => follow(event, '/workflows')}><span class="nav-indicator" aria-hidden="true"></span>Workflows</a>
      <a href="/scripts" class:active={path.startsWith('/scripts')} aria-current={path.startsWith('/scripts') ? 'page' : undefined} onclick={(event) => follow(event, '/scripts')}><span class="nav-indicator" aria-hidden="true"></span>Scripts</a>
      <a href="/schedules" class:active={path.startsWith('/schedules')} aria-current={path.startsWith('/schedules') ? 'page' : undefined} onclick={(event) => follow(event, '/schedules')}><span class="nav-indicator" aria-hidden="true"></span>Schedules</a>
      <a href="/connections" class:active={activeView === 'connections'} aria-current={activeView === 'connections' ? 'page' : undefined} onclick={(event) => follow(event, '/connections')}><span class="nav-indicator" aria-hidden="true"></span>Connections</a>
      <a href="/workspace/audit" class:active={activeView === 'audit'} aria-current={activeView === 'audit' ? 'page' : undefined} onclick={(event) => follow(event, '/workspace/audit')}><span class="nav-indicator" aria-hidden="true"></span>Audit history</a>
      {#if activeWorkspaceRole === 'owner' || identity?.role === 'admin'}<a href="/workspace/settings" class:active={activeView === 'workspace-settings'} aria-current={activeView === 'workspace-settings' ? 'page' : undefined} onclick={(event) => follow(event, '/workspace/settings')}><span class="nav-indicator" aria-hidden="true"></span>Workspace settings</a>{/if}
      {#if identity?.role === 'admin'}<p class="nav-group-label definition-nav-label">Administration</p><a href="/admin/users" class:active={activeView === 'users'} aria-current={activeView === 'users' ? 'page' : undefined} onclick={(event) => follow(event, '/admin/users')}><span class="nav-indicator" aria-hidden="true"></span>Users and access</a><a href="/admin/runners" class:active={activeView === 'runners'} aria-current={activeView === 'runners' ? 'page' : undefined} onclick={(event) => follow(event, '/admin/runners')}><span class="nav-indicator" aria-hidden="true"></span>Runners</a><a href="/admin/runtime-profiles" class:active={activeView === 'runtime-profiles'} aria-current={activeView === 'runtime-profiles' ? 'page' : undefined} onclick={(event) => follow(event, '/admin/runtime-profiles')}><span class="nav-indicator" aria-hidden="true"></span>Runtime profiles</a><a href="/admin/resources" class:active={activeView === 'resources'} aria-current={activeView === 'resources' ? 'page' : undefined} onclick={(event) => follow(event, '/admin/resources')}><span class="nav-indicator" aria-hidden="true"></span>Resource policy</a><a href="/admin/retention" class:active={activeView === 'retention'} aria-current={activeView === 'retention' ? 'page' : undefined} onclick={(event) => follow(event, '/admin/retention')}><span class="nav-indicator" aria-hidden="true"></span>Retention</a><a href="/admin/usage" class:active={activeView === 'usage'} aria-current={activeView === 'usage' ? 'page' : undefined} onclick={(event) => follow(event, '/admin/usage')}><span class="nav-indicator" aria-hidden="true"></span>Usage</a>{/if}
    </nav>
  </aside>

  <div class="main-column">
    <header class="topbar">
      <div class="breadcrumbs"><span>{workspaces.find((item) => item.id === selectedWorkspaceID)?.name ?? 'Workspace'}</span><span aria-hidden="true">/</span><strong>{title}</strong></div>
      <div class="top-actions">
        {#if !workspaceLoading && workspaces.length}<div class="workspace-switcher select-control-wrap"><label class="sr-only" for="workspace">Current workspace</label><select id="workspace" class="text-input select-control" value={selectedWorkspaceID} onchange={selectWorkspace} aria-label="Select workspace">{#each workspaces as workspace (workspace.id)}<option value={workspace.id}>{workspace.name} · {workspace.role}</option>{/each}</select><Icon className="select-indicator" name="chevron-down" size="sm" /></div>{/if}
        {#if activeWorkspaceRole === 'owner'}<button class="button quiet compact workspace-manage-toggle" onclick={() => { workspaceMembersOpen = !workspaceMembersOpen; mobileMenuOpen = false; }}>Members</button>{/if}
        {#if selectedWorkspaceID}<button class="button quiet compact workspace-create-toggle" onclick={() => { workspaceCreateOpen = !workspaceCreateOpen; workspaceError = ''; }}>New workspace</button>{/if}
        <span class="system-health"><span class:connected={coreReachable === true}></span>{coreReachable === null ? 'Core status unknown' : coreReachable ? 'Core reachable' : 'Core unavailable'}</span>
        <span class="session-email">{identity?.email}</span><button class="button quiet compact" onclick={signOut}>Sign out</button>
        <button class="icon-button theme-toggle" onclick={toggleTheme} aria-label={isDark ? 'Use light theme' : 'Use dark theme'}><Icon name={isDark ? 'sun' : 'moon'} size="sm" /></button>
      </div>
      <button class="menu-toggle" aria-label="Open navigation" aria-expanded={mobileMenuOpen} onclick={() => mobileMenuOpen = !mobileMenuOpen}>Menu</button>
    </header>
    {#if mobileMenuOpen}
      <nav class="mobile-menu" aria-label="Mobile navigation">
        {#if workspaces.length}<label class="mobile-workspace-label" for="mobile-workspace">Workspace</label><div class="select-control-wrap"><select id="mobile-workspace" class="text-input select-control" value={selectedWorkspaceID} onchange={selectWorkspace}>{#each workspaces as workspace (workspace.id)}<option value={workspace.id}>{workspace.name} · {workspace.role}</option>{/each}</select><Icon className="select-indicator" name="chevron-down" size="sm" /></div>{/if}
        {#if activeWorkspaceRole === 'owner'}<button onclick={() => { mobileMenuOpen = false; workspaceMembersOpen = !workspaceMembersOpen; }}>Manage members</button>{/if}
        {#if selectedWorkspaceID}<button onclick={() => { mobileMenuOpen = false; workspaceCreateOpen = true; workspaceError = ''; }}>New workspace</button>{/if}
        <a href="/runs" onclick={(event) => follow(event, '/runs')}>Runs</a>
        <a href="/workflow-runs" onclick={(event) => follow(event, '/workflow-runs')}>Workflow runs</a>
        {#if canOperate}<a href="/runs/new" onclick={(event) => follow(event, '/runs/new')}>New execution</a>{/if}
        <a href="/workflows" onclick={(event) => follow(event, '/workflows')}>Workflows</a>
        <a href="/scripts" onclick={(event) => follow(event, '/scripts')}>Scripts</a>
        <a href="/schedules" onclick={(event) => follow(event, '/schedules')}>Schedules</a>
        <a href="/connections" onclick={(event) => follow(event, '/connections')}>Connections</a>
        <a href="/workspace/audit" onclick={(event) => follow(event, '/workspace/audit')}>Audit history</a>
        {#if activeWorkspaceRole === 'owner' || identity?.role === 'admin'}<a href="/workspace/settings" onclick={(event) => { mobileMenuOpen = false; follow(event, '/workspace/settings'); }}>Workspace settings</a>{/if}
        {#if identity?.role === 'admin'}<a href="/admin/users" onclick={(event) => follow(event, '/admin/users')}>Users and access</a><a href="/admin/runners" onclick={(event) => follow(event, '/admin/runners')}>Runners</a><a href="/admin/runtime-profiles" onclick={(event) => follow(event, '/admin/runtime-profiles')}>Runtime profiles</a><a href="/admin/resources" onclick={(event) => follow(event, '/admin/resources')}>Resource policy</a><a href="/admin/retention" onclick={(event) => follow(event, '/admin/retention')}>Retention</a><a href="/admin/usage" onclick={(event) => follow(event, '/admin/usage')}>Usage</a>{/if}
        <button onclick={() => { mobileMenuOpen = false; void signOut(); }}>Sign out</button>
        <button onclick={toggleTheme}>{isDark ? 'Use light theme' : 'Use dark theme'}</button>
      </nav>
    {/if}

    {#key workspaceRevision}<main id="main-content" class="page-content">
      {#if workspaceLoading}
        <div class="loading-state" role="status"><span class="spinner" aria-hidden="true"></span><span>Loading workspaces</span></div>
      {:else if workspaceError && !workspaces.length}
        <section class="feedback error-panel" role="alert"><div><h2>Workspace access is unavailable</h2><p>{workspaceError}</p></div><button class="button quiet" onclick={() => void loadWorkspaces()}>Try again</button></section>
      {:else}
        {#if !selectedWorkspaceID}<section class="workspace-empty" aria-labelledby="workspace-empty-title"><p class="eyebrow">Workspace access</p><h1 id="workspace-empty-title">No workspace membership</h1><p>Your account is not currently a member of a workspace. Create one to begin, or ask an instance administrator to grant membership.</p><button class="button primary" onclick={() => { workspaceCreateOpen = true; workspaceError = ''; }}>Create workspace</button></section>{/if}
        {#if workspaceMembersOpen && selectedWorkspaceID && activeWorkspaceRole === 'owner'}<WorkspaceMembers {api} workspaceID={selectedWorkspaceID} onConnect={expireSession} onClose={() => workspaceMembersOpen = false} />{/if}
        {#if workspaceCreateOpen}<form class="workspace-create-panel" onsubmit={createWorkspace}><div><label for="workspace-name">New workspace name</label><input id="workspace-name" class="text-input" bind:value={workspaceName} maxlength="120" required /><small>You will be added as its owner.</small></div><div class="workspace-create-actions"><button type="button" class="button quiet" onclick={() => { workspaceCreateOpen = false; workspaceName = ''; }}>Dismiss</button><button type="submit" class="button primary" disabled={workspaceSaving}>{workspaceSaving ? 'Creating…' : 'Create workspace'}</button></div>{#if workspaceError}<p role="alert" class="form-error">{workspaceError}</p>{/if}</form>{/if}
        {#if selectedWorkspaceID}
      {#if activeView === 'workspace-settings' && (activeWorkspaceRole === 'owner' || identity?.role === 'admin')}
        <WorkspaceSettings {api} workspace={workspaces.find((item) => item.id === selectedWorkspaceID)!} onSaved={(updated) => { workspaces = workspaces.map((item) => item.id === updated.id ? updated : item).sort((left, right) => left.name.localeCompare(right.name)); }} onDeleted={workspaceDeleted} onConnect={expireSession} />
      {:else if activeView === 'workspace-settings'}
        <section class="feedback error-panel" role="alert"><div><h2>Workspace owner access required</h2><p>Your account cannot change workspace settings.</p></div></section>
      {:else if activeView === 'retention' && identity?.role === 'admin'}
        <Retention {api} onConnect={expireSession} />
      {:else if activeView === 'usage' && identity?.role === 'admin'}
        <Usage {api} onConnect={expireSession} />
      {:else if activeView === 'usage'}
        <section class="feedback error-panel" role="alert"><div><h2>Administrator access required</h2><p>Your account cannot inspect instance usage.</p></div></section>
      {:else if activeView === 'retention'}
        <section class="feedback error-panel" role="alert"><div><h2>Administrator access required</h2><p>Your account cannot manage instance retention.</p></div></section>
      {:else if activeView === 'users' && identity?.role === 'admin'}
        <Users {api} {identity} onConnect={expireSession} />
      {:else if activeView === 'users'}
        <section class="feedback error-panel" role="alert"><div><h2>Administrator access required</h2><p>Your account cannot manage instance users.</p></div></section>
      {:else if activeView === 'runners' && identity?.role === 'admin'}
        <Runners {api} onConnect={expireSession} />
      {:else if activeView === 'runtime-profiles' && identity?.role === 'admin'}
        <RuntimeProfiles {api} onConnect={expireSession} />
      {:else if activeView === 'resources' && identity?.role === 'admin'}
        <Resources {api} onConnect={expireSession} />
      {:else if activeView === 'runners' || activeView === 'runtime-profiles' || activeView === 'resources'}
        <section class="feedback error-panel" role="alert"><div><h2>Administrator access required</h2><p>Your account cannot manage instance execution settings.</p></div></section>
      {:else if activeView === 'audit'}
        <WorkspaceAudit {api} onConnect={expireSession} />
      {:else if activeView === 'workflow-run-history'}
        <WorkflowRunHistory {api} {navigate} onConnect={expireSession} />
      {:else if activeView === 'connections'}
        <Connections {api} {canOperate} onConnect={expireSession} {authRevision} />
      {:else if activeView === 'definitions'}
        {#if !canOperate && path.endsWith('/new')}<section class="feedback error-panel" role="alert"><div><h2>Operator access required</h2><p>Your account can inspect definitions but cannot create them.</p></div></section>
        {:else}<Definitions {api} {path} {navigate} onConnect={expireSession} {authRevision} {canOperate} />{/if}
      {:else if activeView === 'schedules'}
        {#if !canOperate && path.endsWith('/new')}<section class="feedback error-panel" role="alert"><div><h2>Operator access required</h2><p>Your account can inspect schedules but cannot create them.</p></div></section>
        {:else}<Schedules {api} {path} {navigate} onConnect={expireSession} {authRevision} {canOperate} />{/if}
      {:else if activeView === 'runs'}
        <div class="page-heading">
          <div><p class="eyebrow">Execution control</p><h1>Runs</h1><p class="page-description">Inspect submitted task executions and their current state.</p></div>
          <div class="heading-actions"><button class="button quiet" onclick={refreshRuns} disabled={loading}>Refresh</button>{#if canOperate}<button class="button primary" onclick={() => navigate('/runs/new')}>New execution</button>{/if}</div>
        </div>
        <section class="resource-status" aria-labelledby="resource-status-title">
          <div class="resource-status-heading"><div><h2 id="resource-status-title">Runner capacity</h2><p>Resource admission for queued task attempts.</p></div><button class="button quiet compact" onclick={refreshResourceStatus} disabled={resourceStatusLoading}>{resourceStatusLoading ? 'Refreshing…' : 'Refresh status'}</button></div>
          {#if resourceStatusError}<p class="resource-status-message error-text" role="alert">{resourceStatusError}</p>
          {:else if !resourceStatus}<p class="resource-status-message">Waiting for a Runner resource report.</p>
          {:else if !resourceStatus.available}<p class="resource-status-message">{resourceStatus.execution_enabled ? 'Runner has not reported capacity yet.' : 'Execution is disabled in Core; no task will be admitted.'}</p>
          {:else}
            <div class="resource-status-values">
              {#if resourceStatus.runner_id}<div><span>Runner</span><strong>{resourceStatus.runner_id}</strong></div>{/if}
              <div><span>Profile</span><strong>{resourceStatus.profile}</strong></div>
              <div><span>Telemetry</span><strong class:warning-text={resourceStatus.telemetry !== 'healthy'}>{resourceStatus.stale ? 'stale' : resourceStatus.telemetry}</strong></div>
              <div><span>Memory available to tasks</span><strong>{resourceBytes(resourceStatus.effective_memory_free_bytes)}</strong></div>
              <div><span>CPU capacity</span><strong>{typeof resourceStatus.effective_cpu_cores === 'number' ? `${resourceStatus.effective_cpu_cores.toFixed(2)} cores` : 'Unavailable'}</strong></div>
              <div class="resource-wait"><span>Admission</span><strong>{!resourceStatus.execution_enabled ? 'Execution disabled' : resourceStatus.stale ? 'Runner report stale' : resourceStatus.wait_reason ? resourceStatus.wait_reason.replaceAll('_', ' ') : 'No wait reason reported'}</strong></div>
            </div>
            {#if !resourceStatus.execution_enabled}<p class="resource-status-message warning-text">Core execution is disabled. The Runner report is informational; queued tasks will not start.</p>
            {:else if resourceStatus.stale || resourceStatus.telemetry !== 'healthy'}<p class="resource-status-message warning-text">Telemetry is {resourceStatus.stale ? 'stale' : resourceStatus.telemetry}; admission remains governed by the Runner policy.</p>{/if}
            {#if resourceStatus.updated_at}<p class="resource-status-updated">Updated {timeLabel(resourceStatus.updated_at)}</p>{/if}
          {/if}
        </section>
        {#if listError}
          <section class="feedback error-panel" role="alert"><Icon className="feedback-icon" name="alert-triangle" size="sm" /><div><h2>Runs could not be loaded</h2><p>{listError}</p><p class="hint">Core API: <code>GET /api/v1/runs</code></p></div><button class="button quiet" onclick={refreshRuns}>Try again</button></section>
        {:else if loading}
          <div class="loading-state" role="status"><span class="spinner" aria-hidden="true"></span><span>Loading runs</span></div>
        {:else if runs.length === 0}
          <section class="empty-state"><Icon className="empty-icon" name="runs" size="md" /><div><h2>No executions yet</h2><p>{canOperate ? 'Submit a script to create the first run. The runner executes it in a temporary OCI container.' : 'No executions have been submitted to this instance.'}</p></div></section>
        {:else}
          <div class="list-meta"><span>{runs.length} {runs.length === 1 ? 'run' : 'runs'}</span><span>Newest first</span></div>
          <div class="run-table-wrap"><table class="run-table">
            <thead><tr><th scope="col">Run ID</th><th scope="col">State</th><th scope="col">Runtime image</th><th scope="col">Created</th><th scope="col">Duration</th><th scope="col"><span class="visually-hidden">Open</span></th></tr></thead>
            <tbody>{#each runs as run (run.id)}
              <tr>
                <td data-label="Run ID"><a class="mono run-link" href={'/runs/' + encodeURIComponent(run.id)} onclick={(event) => follow(event, '/runs/' + encodeURIComponent(run.id))}>{run.id}</a></td>
                <td data-label="State"><span class="state-text" class:success={run.state === 'succeeded'} class:danger={run.state === 'failed'} class:running={['queued','starting','running'].includes(run.state)}><span class="state-dot"></span>{stateLabel(run.state)}</span></td>
                <td data-label="Runtime image"><span class="mono muted-text">{run.image ?? 'Not recorded'}</span></td>
                <td data-label="Created">{timeLabel(run.created_at)}</td>
                <td data-label="Duration">{elapsed(run.started_at, runEnd(run))}</td>
                <td class="row-action"><a href={'/runs/' + encodeURIComponent(run.id)} aria-label={'Open run ' + run.id} onclick={(event) => follow(event, '/runs/' + encodeURIComponent(run.id))}>Inspect</a></td>
              </tr>
            {/each}</tbody>
          </table></div>
          {#if nextRunCursor}<div class="load-older"><button class="button quiet" onclick={loadMoreRuns} disabled={loadingMore}>{loadingMore ? 'Loading…' : 'Load older runs'}</button></div>{/if}
        {/if}
      {:else if activeView === 'new' && !canOperate}
        <section class="feedback error-panel" role="alert"><div><h2>Operator access required</h2><p>Your account can inspect runs but cannot submit executions.</p></div></section>
      {:else if activeView === 'new'}
        <div class="page-heading"><div><p class="eyebrow">Manual trigger</p><h1>New execution</h1><p class="page-description">Run a script in an isolated container. Resource limits are set by the runner.</p></div><a class="button quiet back-link" href="/runs" onclick={(event) => follow(event, '/runs')}>Back to runs</a></div>
        <form class="execution-form" onsubmit={createRun}>
          <div class="form-main">
            <section class="form-section source-section">
              <div class="section-title"><div><h2>Script source</h2><p>Use source supported by the selected runtime image.</p></div><span class="file-label">script</span></div>
              <label class="visually-hidden" for="script-source">Script source code</label>
              <textarea id="script-source" class="code-editor" bind:value={script} spellcheck="false" autocapitalize="off" autocomplete="off" autocorrect="off" aria-describedby="script-help"></textarea>
              <p class="field-hint" id="script-help">The source is submitted to Core over the authenticated API.</p>
            </section>
            <section class="form-section runtime-section">
              <div class="section-title"><div><h2>Runtime</h2><p>Use a maintained OCI image. Pin a digest for reproducible execution.</p></div></div>
              <label for="runtime-image">Approved container image</label><div class="select-wrap"><select id="runtime-image" class="text-input mono" bind:value={image} disabled={authState !== 'authenticated' || allowedImages.length === 0} required>
                {#if allowedImages.length === 0}<option value="">{authState === 'authenticated' ? 'No approved images available' : 'Sign in to load approved images'}</option>{/if}
                {#each allowedImages as allowedImage}<option value={allowedImage}>{allowedImage}</option>{/each}
              </select><Icon className="select-indicator" name="chevron-down" size="sm" /></div>
              <p class="field-hint">Images are configured by the operator and pinned to verified digests.</p>
              {#if runtimeError}<p class="form-error" role="alert">{runtimeError}</p>{/if}
            </section>
          </div>
          <aside class="form-inspector">
            <div class="inspector-heading"><h2>Execution settings</h2></div>
            {#if canRequestUnlimited}<label class="unlimited-timeout" for="unlimited-duration"><input id="unlimited-duration" type="checkbox" bind:checked={unlimitedDuration} /><span>No wall-clock timeout</span></label>{/if}
            {#if unlimitedDuration}<p class="field-hint">The execution remains subject to Runner resource limits and can be cancelled by an operator.</p>
            {:else}<label for="timeout">Timeout</label><div class="input-suffix"><input id="timeout" class="text-input" type="number" min="1" max="3600" step="1" bind:value={timeoutSeconds} required /><span>seconds</span></div><p class="field-hint">The runner terminates the container when this limit is reached.</p>{/if}
            <div class="policy-note"><Icon className="policy-mark" name="info" size="xs" /><p>CPU and memory are controlled by the active runner policy.</p></div>
            {#if createError}<p class="form-error" role="alert">{createError}</p>{/if}
            <button class="button primary submit-button" type="submit" disabled={saving}>{saving ? 'Submitting…' : 'Submit execution'}</button>
          </aside>
        </form>
      {:else}
        {#if selectedRun}
          <div class="page-heading detail-heading"><div><p class="eyebrow">Execution <span class="mono">{selectedRun.id}</span></p><h1>Run detail</h1><p class="page-description">Submitted {timeLabel(selectedRun.created_at)}</p></div><div class="heading-actions">{#if canOperate && ['queued','running'].includes(selectedRun.state)}<button class="button danger" onclick={() => { cancelDialogOpen = true; cancelError = ''; }}>Cancel execution</button>{/if}<button class="button quiet" onclick={() => copyText(selectedRun!.id, 'Run ID copied')}>Copy run ID</button><button class="button quiet" onclick={() => navigate('/runs')}>All runs</button></div></div>
          {#if detailError}<div class="inline-error" role="alert">Latest update failed: {detailError}</div>{/if}
          <section class="detail-summary">
            <div class="summary-state"><span class="eyebrow">Current state</span><span class="state-text large" class:success={selectedRun.state === 'succeeded'} class:danger={selectedRun.state === 'failed'} class:running={['queued','starting','running'].includes(selectedRun.state)}><span class="state-dot"></span>{stateLabel(selectedRun.state)}</span></div>
            <div><span class="eyebrow">Runtime image</span><span class="mono value-line">{selectedRun.image ?? 'Not recorded'}</span></div>
            <div><span class="eyebrow">Duration</span><span class="value-line">{elapsed(selectedRun.started_at, runEnd(selectedRun))}</span></div>
            <div><span class="eyebrow">Wall-clock limit</span><span class="value-line">{selectedRun.timeout_seconds === 0 ? 'Unlimited' : `${selectedRun.timeout_seconds}s`}</span></div>
            <div><span class="eyebrow">Exit code</span><span class="mono value-line">{selectedRun.exit_code == null ? 'Not recorded' : selectedRun.exit_code}</span></div>
            <div><span class="eyebrow">Effective task limits</span><span class="value-line">{#if selectedRun.effective_limits}{resourceBytes(selectedRun.effective_limits.memory_bytes)} memory · {selectedRun.effective_limits.cpu_cores.toFixed(2)} CPU · {selectedRun.effective_limits.pid_limit} PIDs · {resourceBytes(selectedRun.effective_limits.tmpfs_bytes)} tmpfs{:else}Not recorded{/if}</span></div>
            <div><span class="eyebrow">Container peak observed (sampled)</span><span class="value-line">{#if selectedRun.observed_usage}{(selectedRun.observed_usage.peak_cpu_millicores / 1000).toFixed(2)} CPU cores · {resourceBytes(selectedRun.observed_usage.peak_memory_bytes)} memory · {selectedRun.observed_usage.samples} samples{:else}No samples recorded{/if}</span><span class="field-hint">Samples can miss spikes between readings; enforced limits are shown separately.</span></div>
          </section>
          {#if selectedRun.error}<section class="detail-error"><h2>Execution error</h2><pre>{selectedRun.error}</pre></section>{/if}
          {#if selectedRun.state === 'succeeded' && selectedRun.output !== undefined && selectedRun.output !== null}<section class="detail-error output-panel"><h2>Structured output</h2><pre>{typeof selectedRun.output === 'string' ? selectedRun.output : JSON.stringify(selectedRun.output, null, 2)}</pre></section>{/if}
          <section class="log-panel">
            <div class="log-heading"><div><h2>Output</h2><span class="log-caption">Captured from the task container</span></div><button class="button quiet compact" onclick={() => copyText(logText(selectedRun?.logs), 'Output copied')} disabled={!logText(selectedRun?.logs)}>Copy output</button></div>
            {#if logText(selectedRun.logs)}<pre class="log-content" aria-label="Execution output">{logText(selectedRun.logs)}</pre>
            {:else if ['queued','starting','running','cancel_requested'].includes(selectedRun.state)}<div class="log-waiting" role="status"><span class="spinner" aria-hidden="true"></span><span>Waiting for task output</span></div>
            {:else}<div class="log-empty">No output was recorded for this attempt.</div>{/if}
          </section>
          <AttemptArtifacts api={api} attemptID={selectedRun.id} refreshWhileActive={['queued', 'starting', 'running', 'cancel_requested'].includes(selectedRun.state)} onConnect={expireSession} />
          {#if copied}<div class="sr-status" role="status">{copied}</div>{/if}
        {:else if detailError}
          <section class="feedback error-panel" role="alert"><Icon className="feedback-icon" name="alert-triangle" size="sm" /><div><h2>Execution could not be loaded</h2><p>{detailError}</p><p class="hint">Core API: <code>GET /api/v1/runs/&#123;id&#125;</code></p></div><button class="button quiet" onclick={() => loadRun(runId)}>Try again</button></section>
        {:else}<div class="loading-state" role="status"><span class="spinner" aria-hidden="true"></span><span>Loading execution</span></div>{/if}
        {/if}
      {/if}
      {/if}
    </main>{/key}
  </div>

  <nav class="mobile-tabs" aria-label="Quick navigation">
    <a href="/runs" class:current={activeView === 'runs' || activeView === 'detail'} aria-current={activeView === 'runs' || activeView === 'detail' ? 'page' : undefined} onclick={(event) => follow(event, '/runs')}><Icon name="runs" size="sm" /><span>Runs</span></a>
    <a href="/workflows" class:current={path.startsWith('/workflows')} aria-current={path.startsWith('/workflows') ? 'page' : undefined} onclick={(event) => follow(event, '/workflows')}><Icon name="workflow" size="sm" /><span>Workflows</span></a>
    <a href="/scripts" class:current={path.startsWith('/scripts')} aria-current={path.startsWith('/scripts') ? 'page' : undefined} onclick={(event) => follow(event, '/scripts')}><Icon name="file-code" size="sm" /><span>Scripts</span></a>
    <a href="/schedules" class:current={path.startsWith('/schedules')} aria-current={path.startsWith('/schedules') ? 'page' : undefined} onclick={(event) => follow(event, '/schedules')}><Icon name="calendar" size="sm" /><span>Schedule</span></a>
    {#if canOperate}<a href="/runs/new" class:current={activeView === 'new'} aria-current={activeView === 'new' ? 'page' : undefined} onclick={(event) => follow(event, '/runs/new')}><Icon name="plus" size="sm" /><span>New run</span></a>{/if}
  </nav>
  <ConfirmDialog
    open={cancelDialogOpen}
    title="Cancel this execution?"
    description="Intervalis will request termination from the Runner. The run remains in cancellation requested state until the container is stopped and the terminal result is persisted."
    resource={selectedRun?.id ?? ''}
    consequence="External side effects already performed by the script cannot be rolled back."
    confirmLabel="Request cancellation"
    destructive={true}
    pending={cancelPending}
    error={cancelError}
    oncancel={() => { if (!cancelPending) cancelDialogOpen = false; }}
    onconfirm={() => void requestRunCancellation()}
  />
</div>
{/if}

<style>
  .unlimited-timeout { display: flex; align-items: center; gap: 8px; min-height: 36px; margin-bottom: 8px; font-size: 12px; cursor: pointer; }
  .unlimited-timeout input { width: 14px; height: 14px; margin: 0; accent-color: var(--accent); }
  :global(.workspace-select small) { color: var(--muted); padding-left: 3px; font-size: 10px; }
  :global(.workspace-label) { color: var(--muted); font-size: 11px; padding-left: 3px; }
  :global(.workspace-switcher) { width: min(250px, 28vw); min-width: 120px; }
  :global(.workspace-switcher .select-control) { width: 100%; min-width: 0; height: 34px; font-size: 11px; }
  :global(.workspace-create-toggle) { min-height: 32px; }
  :global(.workspace-create-panel) { display: flex; flex-wrap: wrap; align-items: end; justify-content: space-between; gap: 14px; margin-bottom: 18px; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 14px; }
  :global(.workspace-create-panel > div:first-child) { display: grid; min-width: min(100%, 280px); gap: 6px; }
  :global(.workspace-create-panel label) { font-size: 12px; font-weight: 550; }
  :global(.workspace-create-panel small) { color: var(--muted); font-size: 11px; }
  :global(.workspace-create-actions) { display: flex; gap: 8px; }
  :global(.workspace-create-panel > .form-error) { flex-basis: 100%; margin: 0; }
  :global(.workspace-empty) { display: grid; justify-items: start; gap: 12px; max-width: 620px; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 22px; }
  :global(.workspace-empty h1) { margin: 0; font-size: 21px; font-weight: 620; }
  :global(.workspace-empty p:not(.eyebrow)) { max-width: 540px; margin: 0; color: var(--muted); line-height: 1.5; }
  :global(.mobile-workspace-label) { padding: 8px 10px 0; color: var(--muted); font-size: 11px; }
  @media (max-width: 820px) {
    :global(.workspace-switcher) { width: min(190px, 38vw); }
    :global(.workspace-switcher .select-control) { height: 36px; }
    :global(.workspace-create-toggle) { display: none; }
  }
  @media (max-width: 560px) {
    :global(.workspace-switcher) { width: min(160px, 40vw); min-width: 100px; }
    :global(.workspace-create-panel) { align-items: stretch; flex-direction: column; }
    :global(.workspace-create-actions .button) { flex: 1; }
  }
</style>
