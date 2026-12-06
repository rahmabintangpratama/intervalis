<script lang="ts">
  import { onMount } from 'svelte';
  import { ApiError, type ArtifactRecord, type IntervalisApi } from './lib/api';
  import { timeLabel } from './lib/format';

  export let api: IntervalisApi;
  export let attemptID: string;
  export let refreshWhileActive = false;
  export let onConnect: () => void;

  let artifacts: ArtifactRecord[] = [];
  let loading = true;
  let error = '';
  let downloadingID = '';
  let downloadError = '';
  let refreshTimer: ReturnType<typeof setInterval> | undefined;
  let requestInFlight = false;
  let requestAttemptID = '';
  let requestSequence = 0;
  let activeAttemptID = '';
  let mounted = true;
  let activeRefreshStarted = false;
  let refreshAfterActive = false;
  let visibilityHandler: (() => void) | undefined;

  $: if (attemptID && attemptID !== activeAttemptID) {
    activeAttemptID = attemptID;
    artifacts = [];
    error = '';
    downloadError = '';
    downloadingID = '';
    void loadArtifacts();
  }

  $: if (refreshWhileActive) activeRefreshStarted = true;
  $: if (!refreshWhileActive && activeRefreshStarted) {
    activeRefreshStarted = false;
    refreshAfterActive = true;
    if (!requestInFlight) {
      refreshAfterActive = false;
      void loadArtifacts(true);
    }
  }

  onMount(() => {
    visibilityHandler = () => {
      syncRefreshTimer(refreshWhileActive);
      if (!document.hidden) void loadArtifacts(refreshWhileActive);
    };
    document.addEventListener('visibilitychange', visibilityHandler);
    syncRefreshTimer(refreshWhileActive);
    return () => {
      mounted = false;
      if (refreshTimer) clearInterval(refreshTimer);
      if (visibilityHandler) document.removeEventListener('visibilitychange', visibilityHandler);
    };
  });

  $: if (mounted) syncRefreshTimer(refreshWhileActive);

  function syncRefreshTimer(active: boolean) {
    const shouldRefresh = mounted && active && !document.hidden;
    if (!shouldRefresh && refreshTimer) {
      clearInterval(refreshTimer);
      refreshTimer = undefined;
    } else if (shouldRefresh && !refreshTimer) {
      refreshTimer = setInterval(() => void loadArtifacts(true), 5000);
    }
  }

  async function loadArtifacts(background = false) {
    const requestedAttemptID = attemptID;
    if (document.hidden) return;
    if (!requestedAttemptID || (requestInFlight && requestAttemptID === requestedAttemptID)) return;
    const requestID = ++requestSequence;
    requestInFlight = true;
    requestAttemptID = requestedAttemptID;
    if (!background) { loading = true; error = ''; }
    try {
      const items = await api.listAttemptArtifacts(requestedAttemptID);
      if (mounted && requestID === requestSequence && requestedAttemptID === attemptID) artifacts = items;
    } catch (value) {
      if (mounted && requestID === requestSequence && requestedAttemptID === attemptID) {
        error = value instanceof Error ? value.message : 'Artifacts could not be loaded.';
        if (value instanceof ApiError && value.status === 401) onConnect();
      }
    } finally {
      if (requestID === requestSequence) {
        requestInFlight = false;
        requestAttemptID = '';
        if (mounted) loading = false;
        if (mounted && refreshAfterActive) {
          refreshAfterActive = false;
          void loadArtifacts(true);
        }
      }
    }
  }

  function fileSize(bytes: number) {
    if (!Number.isFinite(bytes) || bytes < 0) return 'Size unavailable';
    if (bytes < 1024) return String(bytes) + ' B';
    if (bytes < 1024 ** 2) return (bytes / 1024).toFixed(1) + ' KiB';
    return (bytes / 1024 ** 2).toFixed(1) + ' MiB';
  }

  async function download(artifact: ArtifactRecord) {
    if (downloadingID) return;
    downloadingID = artifact.id;
    downloadError = '';
    try {
      const blob = await api.downloadAttemptArtifact(attemptID, artifact.id);
      const url = URL.createObjectURL(blob);
      const link = document.createElement('a');
      link.href = url;
      link.download = artifact.filename;
      link.hidden = true;
      document.body.append(link);
      link.click();
      link.remove();
      window.setTimeout(() => URL.revokeObjectURL(url), 30_000);
    } catch (value) {
      downloadError = value instanceof Error ? value.message : 'Artifact download failed.';
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { downloadingID = ''; }
  }
</script>

<section class="artifact-panel" aria-labelledby={'artifact-heading-' + attemptID}>
  <div class="artifact-heading">
    <div><h3 id={'artifact-heading-' + attemptID}>Artifacts</h3><p>Files produced by this attempt.</p></div>
    <button class="button quiet compact" type="button" onclick={() => void loadArtifacts()} disabled={loading}>Refresh</button>
  </div>
  {#if error}<p class="artifact-error" role="alert">{error}</p>
  {:else if loading}<p class="artifact-status" role="status">Loading artifacts…</p>
  {:else if artifacts.length === 0}<p class="artifact-empty">No artifacts have been uploaded for this attempt yet.</p>
  {:else}
    <ul class="artifact-list">
      {#each artifacts as artifact (artifact.id)}
        <li class="artifact-item">
          <div class="artifact-file">
            <strong title={artifact.filename}>{artifact.filename}</strong>
            <span>{fileSize(artifact.size_bytes)} · {artifact.media_type} · {timeLabel(artifact.created_at)}</span>
          </div>
          <button class="button quiet compact artifact-download" type="button" onclick={() => void download(artifact)} disabled={!!downloadingID} aria-label={'Download ' + artifact.filename}>
            {downloadingID === artifact.id ? 'Preparing…' : 'Download'}
          </button>
          <details class="artifact-integrity"><summary>Integrity</summary><code>{artifact.sha256}</code></details>
        </li>
      {/each}
    </ul>
  {/if}
  {#if downloadError}<p class="artifact-error" role="alert">{downloadError}</p>{/if}
</section>

<style>
  .artifact-panel { margin-top: 14px; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 14px; }
  .artifact-heading { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
  .artifact-heading h3 { margin: 0; font-size: 13px; font-weight: 600; }
  .artifact-heading p, .artifact-status, .artifact-empty { margin: 4px 0 0; color: var(--muted); font-size: 11px; line-height: 1.5; }
  .artifact-list { display: grid; gap: 8px; margin: 12px 0 0; padding: 0; list-style: none; }
  .artifact-item { display: grid; grid-template-columns: minmax(0, 1fr) auto; align-items: center; gap: 8px 12px; border-top: 1px solid var(--line); padding-top: 10px; }
  .artifact-file { display: grid; min-width: 0; gap: 4px; }
  .artifact-file strong { overflow-wrap: anywhere; font-size: 12px; font-weight: 550; }
  .artifact-file span { color: var(--muted); font-size: 10px; line-height: 1.45; overflow-wrap: anywhere; }
  .artifact-download { grid-column: 2; grid-row: 1; }
  .artifact-integrity { grid-column: 1 / -1; color: var(--muted); font-size: 10px; }
  .artifact-integrity summary { width: fit-content; cursor: pointer; }
  .artifact-integrity code { display: block; margin-top: 5px; color: var(--ink); overflow-wrap: anywhere; }
  .artifact-error { margin: 9px 0 0; color: var(--danger); font-size: 11px; line-height: 1.45; overflow-wrap: anywhere; }
  @media (max-width: 520px) {
    .artifact-panel { padding: 12px; }
    .artifact-item { grid-template-columns: minmax(0, 1fr); }
    .artifact-download { grid-column: 1; grid-row: auto; justify-self: start; }
  }
</style>
