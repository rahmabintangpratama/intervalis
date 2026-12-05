<script lang="ts">
  import { onMount } from 'svelte';
  import { ApiError, type IntervalisApi, type RetentionPolicy, type RetentionPreview } from './lib/api';
  import { timeLabel } from './lib/format';
  import Icon from './lib/Icon.svelte';

  export let api: IntervalisApi;
  export let onConnect: () => void;

  let policy: RetentionPolicy | null = null;
  let historyDays = '90';
  let artifactDays = '30';
  let preview: RetentionPreview | null = null;
  let loading = true;
  let saving = false;
  let previewing = false;
  let error = '';
  let success = '';

  onMount(() => { void load(); });

  function message(value: unknown) {
    return value instanceof Error ? value.message : 'The retention setting could not be loaded.';
  }

  async function load() {
    loading = true;
    error = '';
    try {
      policy = await api.getRetentionPolicy();
      historyDays = String(policy.execution_history_days);
      artifactDays = String(policy.artifact_days);
    } catch (value) {
      error = message(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { loading = false; }
  }

  async function save(event: SubmitEvent) {
    event.preventDefault();
    const execution_history_days = Number(historyDays);
    const artifact_days = Number(artifactDays);
    if (!Number.isInteger(execution_history_days) || !Number.isInteger(artifact_days) || execution_history_days < 1 || execution_history_days > 3650 || artifact_days < 1 || artifact_days > 3650) {
      error = 'Enter a whole number from 1 to 3650 days for each setting.';
      return;
    }
    saving = true;
    error = '';
    success = '';
    try {
      policy = await api.updateRetentionPolicy({ execution_history_days, artifact_days });
      success = 'Retention policy saved. Eligible terminal history and artifacts are pruned hourly; active and unknown work is retained.';
      preview = null;
    } catch (value) {
      error = message(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { saving = false; }
  }

  async function runPreview() {
    previewing = true;
    error = '';
    try { preview = await api.previewRetention(); }
    catch (value) {
      error = message(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { previewing = false; }
  }

  function formatBytes(bytes: number) {
    if (bytes < 1024) return `${bytes} B`;
    if (bytes < 1024 ** 2) return `${(bytes / 1024).toFixed(1)} KiB`;
    if (bytes < 1024 ** 3) return `${(bytes / 1024 ** 2).toFixed(1)} MiB`;
    return `${(bytes / 1024 ** 3).toFixed(2)} GiB`;
  }
</script>

<svelte:head><title>Retention · Intervalis</title></svelte:head>

<div class="page-heading">
  <div><p class="eyebrow">Instance administration</p><h1>Retention</h1><p class="page-description">Set retention targets and inspect the records that would age past them.</p></div>
  <button class="button quiet" type="button" onclick={() => void load()} disabled={loading}>Refresh</button>
</div>

{#if error}<div class="retention-feedback error" role="alert"><Icon name="alert-triangle" size="sm" />{error}</div>{/if}
{#if success}<div class="retention-feedback success" role="status">{success}</div>{/if}

<section class="retention-panel" aria-labelledby="retention-policy-title">
  <div class="panel-heading"><div><p class="eyebrow">Policy</p><h2 id="retention-policy-title">Retention targets</h2></div></div>
  <p class="retention-note">Policy updates and completed cleanup batches are audited. Active, cancellation-requested, and unknown work is retained. Older artifact files are removed after their database metadata commits.</p>
  {#if loading}<div class="loading-state" role="status"><span class="spinner" aria-hidden="true"></span><span>Loading policy</span></div>
  {:else if policy}
    <form class="retention-form" onsubmit={save}>
      <label class="retention-field" for="history-days"><span>Execution history</span><small>Terminal execution and workflow history.</small><span class="number-field"><input class="text-input" id="history-days" type="number" min="1" max="3650" step="1" bind:value={historyDays} required /><span>days</span></span></label>
      <label class="retention-field" for="artifact-days"><span>Artifacts</span><small>Artifact files from completed attempts.</small><span class="number-field"><input class="text-input" id="artifact-days" type="number" min="1" max="3650" step="1" bind:value={artifactDays} required /><span>days</span></span></label>
      <div class="retention-actions"><button class="button quiet" type="button" onclick={() => void runPreview()} disabled={previewing}>{previewing ? 'Counting…' : 'Preview candidates'}</button><button class="button primary" type="submit" disabled={saving || (historyDays === String(policy.execution_history_days) && artifactDays === String(policy.artifact_days))}>{saving ? 'Saving…' : 'Save policy'}</button></div>
      <p class="retention-updated">Last updated {timeLabel(policy.updated_at)}</p>
    </form>
  {/if}
</section>

{#if preview}
  <section class="retention-panel" aria-labelledby="retention-preview-title">
    <div class="panel-heading"><div><p class="eyebrow">Read-only estimate</p><h2 id="retention-preview-title">Records past the policy cutoffs</h2></div><span class="preview-time">As of {timeLabel(preview.as_of)}</span></div>
    <dl class="preview-grid">
      <div><dt>Terminal attempts</dt><dd>{preview.terminal_attempts.toLocaleString()}</dd></div>
      <div><dt>Workflow runs</dt><dd>{preview.terminal_workflow_runs.toLocaleString()}</dd></div>
      <div><dt>Workflow tasks</dt><dd>{preview.terminal_workflow_tasks.toLocaleString()}</dd></div>
      <div><dt>Skipped schedule occurrences</dt><dd>{preview.scheduled_occurrences.toLocaleString()}</dd></div>
      <div><dt>Artifacts</dt><dd>{preview.artifacts.toLocaleString()}</dd></div>
      <div><dt>Artifact storage</dt><dd>{formatBytes(preview.artifact_bytes)}</dd></div>
    </dl>
    <p class="retention-cutoffs">History before {timeLabel(preview.execution_history_before)} · artifacts before {timeLabel(preview.artifact_before)}. This estimate does not remove data.</p>
  </section>
{/if}

<style>
  .retention-panel { min-width: 0; margin: 0 0 18px; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 17px; }
  .panel-heading { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
  .panel-heading h2 { margin: 3px 0 0; font-size: 15px; line-height: 1.35; }
  .retention-note { margin: 13px 0; border-left: 2px solid var(--warning); padding: 5px 10px; color: var(--muted); font-size: 12px; line-height: 1.5; }
  .retention-form { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 14px; }
  .retention-field { display: grid; align-content: start; gap: 6px; font-size: 12px; font-weight: 550; }
  .retention-field small { min-height: 30px; color: var(--muted); font-size: 11px; font-weight: 400; line-height: 1.4; }
  .number-field { display: flex; align-items: center; gap: 9px; max-width: 230px; color: var(--muted); font-size: 12px; }
  .number-field input { width: 100%; min-width: 0; }
  .retention-actions { grid-column: 1 / -1; display: flex; flex-wrap: wrap; justify-content: end; gap: 8px; border-top: 1px solid var(--line); padding-top: 12px; }
  .retention-updated { grid-column: 1 / -1; margin: -7px 0 0; color: var(--muted); font-size: 11px; }
  .preview-time { color: var(--muted); font-size: 11px; }
  .preview-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px; margin: 16px 0 0; }
  .preview-grid > div { min-width: 0; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface-raised); padding: 12px; }
  .preview-grid dt { color: var(--muted); font-size: 11px; line-height: 1.4; }
  .preview-grid dd { margin: 6px 0 0; font-family: var(--code); font-size: 16px; font-weight: 600; overflow-wrap: anywhere; }
  .retention-cutoffs { margin: 12px 0 0; color: var(--muted); font-size: 11px; line-height: 1.5; overflow-wrap: anywhere; }
  .retention-feedback { display: flex; align-items: center; gap: 8px; margin: 0 0 14px; border: 1px solid var(--line); border-radius: var(--control-radius); padding: 10px 12px; font-size: 12px; line-height: 1.5; }
  .retention-feedback.error { color: var(--danger); background: var(--surface); }
  .retention-feedback.success { color: var(--success); background: var(--surface); }
  @media (max-width: 560px) { .retention-form { grid-template-columns: minmax(0, 1fr); } .retention-actions { justify-content: stretch; } .retention-actions .button { flex: 1; } .preview-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
</style>
