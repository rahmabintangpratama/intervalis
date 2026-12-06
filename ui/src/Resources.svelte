<script lang="ts">
  import { onMount } from 'svelte';
  import { ApiError, type IntervalisApi, type ResourcePolicy } from './lib/api';
  import Icon from './lib/Icon.svelte';

  export let api: IntervalisApi;
  export let onConnect: () => void;

  let policy: ResourcePolicy | null = null;
  let loading = true;
  let refreshing = false;
  let error = '';

  onMount(() => { void load(); });

  async function load() {
    loading = true;
    error = '';
    try {
      policy = await api.getResourcePolicy();
    }
    catch (value) {
      error = value instanceof Error ? value.message : 'Resource policy could not be loaded.';
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { loading = false; }
  }

  async function refresh() { refreshing = true; await load(); refreshing = false; }
  function bytes(value: number) { return value >= 1024 ** 3 ? `${(value / 1024 ** 3).toFixed(2)} GiB` : `${(value / 1024 ** 2).toFixed(0)} MiB`; }
</script>

<svelte:head><title>Resources · Intervalis</title></svelte:head>

<div class="page-heading">
  <div><p class="eyebrow">Administration</p><h1>Resource policy</h1><p class="page-description">Inspect the fixed limits applied during Runner admission.</p></div>
  <button class="button quiet" onclick={refresh} disabled={loading || refreshing}>{refreshing ? 'Refreshing…' : 'Refresh'}</button>
</div>

{#if error}<section class="feedback error-panel" role="alert"><Icon className="feedback-icon" name="alert-triangle" size="sm"/><div><h2>Resource diagnostics unavailable</h2><p>{error}</p></div><button class="button quiet" onclick={refresh}>Try again</button></section>
{:else if loading}<div class="loading-state" role="status"><span class="spinner" aria-hidden="true"></span><span>Loading resource policy</span></div>
{:else if policy}
  <section class="resource-status" aria-labelledby="admission-heading">
    <div class="resource-status-heading"><div><h2 id="admission-heading">Admission policy <span class="status-pill">{policy.policy_version}</span></h2><p>Fixed conservative limits. Core execution gate: {policy.execution_enabled ? 'enabled' : 'disabled'} by deployment configuration.</p></div></div>
    <div class="resource-status-values">
      <div><span>Default per task</span><strong>{bytes(policy.policy.default_attempt_memory_bytes)} · {policy.policy.default_attempt_cpu_cores.toFixed(2)} CPU</strong></div>
      <div><span>Maximum per task</span><strong>{bytes(policy.policy.max_attempt_memory_bytes)} · {policy.policy.max_attempt_cpu_cores.toFixed(2)} CPU</strong></div>
      <div><span>Aggregate reservation</span><strong>{bytes(policy.policy.max_aggregate_memory_bytes)} · {policy.policy.max_aggregate_cpu_cores.toFixed(2)} CPU</strong></div>
      <div><span>Concurrent tasks per Runner</span><strong>{policy.policy.max_concurrent_tasks}</strong></div>
      <div><span>Host headroom</span><strong>{bytes(policy.policy.memory_headroom_bytes)} or {(policy.policy.memory_headroom_fraction * 100).toFixed(0)}% memory · {policy.policy.cpu_headroom_cores.toFixed(2)} CPU</strong></div>
      <div><span>Host load guard</span><strong>{policy.policy.max_host_load_per_cpu.toFixed(2)} load per CPU</strong></div>
      <div><span>Host pressure checks</span><strong>{[policy.policy.require_host_memory_pressure && 'memory', policy.policy.require_host_cpu_pressure && 'CPU', policy.policy.require_host_io_pressure && 'I/O'].filter(Boolean).join(', ') || 'None'}</strong></div>
      <div><span>Pressure thresholds (PSI avg10)</span><strong>Memory {policy.policy.max_memory_psi_some_avg10}% some / {policy.policy.max_memory_psi_full_avg10}% full · CPU {policy.policy.max_cpu_psi_some_avg10}% · I/O {policy.policy.max_io_psi_some_avg10}%</strong></div>
    </div>
    <p class="resource-status-message">These are fixed admission limits, not live capacity readings. Runner profiles determine which pressure checks apply; each Runner's reported capacity and freshness are shown in Runner administration. When the Core execution gate is disabled, Core does not issue new task claims. Task authors receive system-managed resource allocation.</p>
  </section>
{/if}
