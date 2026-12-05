<script lang="ts">
  import { onMount } from 'svelte';
  import { ApiError, type IntervalisApi, type UsageReport } from './lib/api';
  import { timeLabel } from './lib/format';
  import Icon from './lib/Icon.svelte';

  export let api: IntervalisApi;
  export let onConnect: () => void;

  type Window = '24h' | '7d' | '30d';
  let selectedWindow: Window = '7d';
  let report: UsageReport | null = null;
  let loading = true;
  let refreshing = false;
  let error = '';

  const statuses: { key: keyof UsageReport['attempts']; label: string; tone: string }[] = [
    { key: 'queued', label: 'Queued', tone: 'pending' },
    { key: 'running', label: 'Running', tone: 'active' },
    { key: 'cancel_requested', label: 'Cancellation requested', tone: 'pending' },
    { key: 'succeeded', label: 'Succeeded', tone: 'success' },
    { key: 'failed', label: 'Failed', tone: 'danger' },
    { key: 'timed_out', label: 'Timed out', tone: 'danger' },
    { key: 'cancelled', label: 'Cancelled', tone: 'muted' },
    { key: 'unknown', label: 'Unknown outcome', tone: 'warning' }
  ];

  onMount(() => { void load(); });

  async function load() {
    loading = true;
    error = '';
    try {
      report = await api.getUsage(selectedWindow);
    } catch (value) {
      error = value instanceof Error ? value.message : 'Usage data could not be loaded.';
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally {
      loading = false;
    }
  }

  async function refresh() {
    refreshing = true;
    await load();
    refreshing = false;
  }

  function count(value: number) { return value.toLocaleString(); }

  function duration(seconds: number) {
    if (!Number.isFinite(seconds) || seconds < 0) return 'Unavailable';
    const whole = Math.floor(seconds);
    if (whole < 60) return `${whole.toLocaleString()} sec`;
    const minutes = Math.floor(whole / 60);
    if (minutes < 60) return `${minutes.toLocaleString()} min ${whole % 60} sec`;
    const hours = Math.floor(minutes / 60);
    return `${hours.toLocaleString()} hr ${minutes % 60} min`;
  }

  function bytes(value: number) {
    if (!Number.isFinite(value) || value < 0) return 'Unavailable';
    if (value < 1024) return `${count(value)} B`;
    if (value < 1024 ** 2) return `${(value / 1024).toFixed(1)} KiB`;
    if (value < 1024 ** 3) return `${(value / 1024 ** 2).toFixed(1)} MiB`;
    return `${(value / 1024 ** 3).toFixed(2)} GiB`;
  }
</script>

<svelte:head><title>Usage · Intervalis</title></svelte:head>

<div class="page-heading">
  <div>
    <p class="eyebrow">Instance administration</p>
    <h1>Usage</h1>
    <p class="page-description">Review execution volume, known runtime, and retained artifact metadata.</p>
  </div>
  <div class="usage-toolbar">
    <label for="usage-window">Created within</label>
    <span class="usage-window-wrap">
      <select id="usage-window" class="text-input" bind:value={selectedWindow} onchange={() => void load()} disabled={loading}>
        <option value="24h">Last 24 hours</option>
        <option value="7d">Last 7 days</option>
        <option value="30d">Last 30 days</option>
      </select>
      <Icon className="usage-chevron" name="chevron-down" size="sm" />
    </span>
    <button class="button quiet" type="button" onclick={() => void refresh()} disabled={loading || refreshing}>
      <Icon name="refresh" size="sm" />{refreshing ? 'Refreshing…' : 'Refresh'}
    </button>
  </div>
</div>

{#if error}
  <section class="usage-error" role="alert" aria-labelledby="usage-error-title">
    <Icon name="alert-triangle" size="sm" />
    <div><h2 id="usage-error-title">Usage report unavailable</h2><p>{error}</p></div>
    <button class="button quiet compact" type="button" onclick={() => void refresh()}>Try again</button>
  </section>
{:else if loading}
  <div class="loading-state" role="status"><span class="spinner" aria-hidden="true"></span><span>Loading usage report</span></div>
{:else if report}
  <p class="usage-as-of">As of {timeLabel(report.as_of)} · Attempt counts cover attempts created in the selected window.</p>

  <section class="usage-summary" aria-label="Usage summary">
    <article class="usage-card">
      <div class="usage-card-label"><Icon name="runs" size="sm" /><span>Attempts created</span></div>
      <strong>{count(report.attempts.total)}</strong>
      <small>{selectedWindow === '24h' ? 'In the last 24 hours' : `In the last ${selectedWindow}`}</small>
    </article>
    <article class="usage-card">
      <div class="usage-card-label"><Icon name="workflow" size="sm" /><span>Known terminal attempts</span></div>
      <strong>{count(report.completed.count)}</strong>
      <small>Succeeded, failed, timed out, or cancelled</small>
    </article>
    <article class="usage-card">
      <div class="usage-card-label"><Icon name="runs" size="sm" /><span>Measured execution time</span></div>
      <strong>{duration(report.completed.execution_seconds)}</strong>
      <small>From known terminal attempts with start and finish times</small>
    </article>
    <article class="usage-card">
      <div class="usage-card-label"><Icon name="file-code" size="sm" /><span>Retained artifact metadata</span></div>
      <strong>{bytes(report.artifacts.bytes)}</strong>
      <small>{count(report.artifacts.count)} records · retained across all time</small>
    </article>
  </section>

  <section class="usage-panel" aria-labelledby="usage-status-heading">
    <div class="usage-panel-heading">
      <div><p class="eyebrow">Attempt states</p><h2 id="usage-status-heading">Created in this window</h2></div>
      <span class="usage-total">{count(report.attempts.total)} total</span>
    </div>
    <dl class="usage-status-grid">
      {#each statuses as status (status.key)}
        <div class="usage-status-row">
          <dt><span class="usage-dot" class:success={status.tone === 'success'} class:danger={status.tone === 'danger'} class:warning={status.tone === 'warning'} class:active={status.tone === 'active'} class:pending={status.tone === 'pending'}></span>{status.label}</dt>
          <dd>{count(report.attempts[status.key])}</dd>
        </div>
      {/each}
    </dl>
  </section>

  <aside class="usage-note" aria-label="Usage definitions">
    <Icon name="info" size="sm" />
    <p>Measured duration excludes unknown outcomes because completion is unconfirmed. Artifact byte totals come from retained database metadata across all time, independent of the selected window. They do not measure filesystem or host disk occupancy; pruned artifact records are not included.</p>
  </aside>
{/if}

<style>
  .usage-toolbar { display: flex; align-items: center; justify-content: end; gap: 8px; min-width: 0; }
  .usage-toolbar > label { color: var(--muted); font-size: 11px; white-space: nowrap; }
  .usage-window-wrap { position: relative; display: inline-flex; align-items: center; }
  .usage-window-wrap select { min-width: 150px; min-height: 36px; padding: 0 30px 0 10px; appearance: none; }
  .usage-window-wrap :global(.usage-chevron) { position: absolute; right: 9px; color: var(--muted); pointer-events: none; }
  .usage-toolbar .button { display: inline-flex; align-items: center; gap: 7px; white-space: nowrap; }
  .usage-as-of { margin: 0 0 13px; color: var(--muted); font-size: 11px; line-height: 1.5; }
  .usage-summary { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 10px; margin-bottom: 16px; }
  .usage-card { min-width: 0; min-height: 134px; padding: 14px; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); }
  .usage-card-label { display: flex; align-items: center; gap: 7px; min-width: 0; color: var(--muted); font-size: 11px; line-height: 1.4; }
  .usage-card-label :global(.icon) { color: var(--accent); }
  .usage-card > strong { display: block; margin-top: 15px; color: var(--text); font-family: var(--code); font-size: clamp(18px, 2vw, 25px); font-weight: 620; line-height: 1.25; overflow-wrap: anywhere; }
  .usage-card > small { display: block; margin-top: 7px; color: var(--muted); font-size: 10px; line-height: 1.45; overflow-wrap: anywhere; }
  .usage-panel { min-width: 0; margin-bottom: 14px; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 16px; }
  .usage-panel-heading { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
  .usage-panel-heading h2 { margin: 3px 0 0; font-size: 15px; line-height: 1.35; }
  .usage-total { color: var(--muted); font-family: var(--code); font-size: 11px; }
  .usage-status-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 0 28px; margin: 10px 0 0; }
  .usage-status-row { display: flex; align-items: center; justify-content: space-between; gap: 12px; min-width: 0; min-height: 39px; border-top: 1px solid var(--line); }
  .usage-status-row dt { display: flex; align-items: center; gap: 8px; min-width: 0; color: var(--muted); font-size: 11px; overflow-wrap: anywhere; }
  .usage-status-row dd { flex: 0 0 auto; margin: 0; color: var(--text); font-family: var(--code); font-size: 12px; font-weight: 600; }
  .usage-dot { width: 7px; height: 7px; flex: 0 0 auto; border-radius: 50%; background: var(--muted); }
  .usage-dot.success { background: var(--success); }
  .usage-dot.danger { background: var(--danger); }
  .usage-dot.warning { background: var(--warning); }
  .usage-dot.active { background: var(--accent); }
  .usage-dot.pending { background: var(--text-subtle); }
  .usage-note { display: flex; align-items: flex-start; gap: 9px; border-left: 2px solid var(--accent); padding: 7px 10px; color: var(--muted); }
  .usage-note :global(.icon) { margin-top: 1px; color: var(--accent); }
  .usage-note p { margin: 0; font-size: 11px; line-height: 1.55; }
  .usage-error { display: flex; align-items: center; gap: 11px; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 13px; color: var(--danger); }
  .usage-error h2 { margin: 0 0 3px; font-size: 13px; }
  .usage-error p { margin: 0; color: var(--muted); font-size: 11px; line-height: 1.45; overflow-wrap: anywhere; }
  .usage-error .button { margin-left: auto; flex: 0 0 auto; }
  @media (max-width: 900px) { .usage-summary { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
  @media (max-width: 560px) {
    .page-heading { align-items: flex-start; gap: 12px; }
    .usage-toolbar { width: 100%; justify-content: flex-start; flex-wrap: wrap; }
    .usage-summary { gap: 8px; }
    .usage-card { min-height: 122px; padding: 11px; }
    .usage-card > strong { margin-top: 12px; font-size: 18px; }
    .usage-status-grid { grid-template-columns: minmax(0, 1fr); }
  }
  @media (max-width: 380px) { .usage-toolbar > label { width: 100%; } .usage-window-wrap { flex: 1; } .usage-window-wrap select { width: 100%; } }
</style>
