<script lang="ts">
  import { onMount } from 'svelte';
  import { ApiError, type IntervalisApi, type RegisteredRunner, type ResourcePolicy } from './lib/api';
  import { timeLabel } from './lib/format';
  import Icon from './lib/Icon.svelte';

  export let api: IntervalisApi;
  export let onConnect: () => void;

  let policy: ResourcePolicy | null = null;
  let runners: RegisteredRunner[] = [];
  let loading = true;
  let refreshing = false;
  let error = '';

  onMount(() => { void load(); });

  async function load() {
    loading = true;
    error = '';
    try {
      const [loadedPolicy, registry] = await Promise.all([api.getResourcePolicy(), api.listRunners()]);
      policy = loadedPolicy;
      runners = registry.items;
    }
    catch (value) {
      error = value instanceof Error ? value.message : 'Resource diagnostics could not be loaded.';
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { loading = false; }
  }

  async function refresh() { refreshing = true; await load(); refreshing = false; }
  function bytes(value: number) { return value >= 1024 ** 3 ? `${(value / 1024 ** 3).toFixed(2)} GiB` : `${(value / 1024 ** 2).toFixed(0)} MiB`; }
  function storageBytes(value: number) {
    if (!Number.isFinite(value) || value < 0) return 'Unavailable';
    if (value < 1024) return `${value} B`;
    if (value < 1024 ** 2) return `${(value / 1024).toFixed(1)} KiB`;
    if (value < 1024 ** 3) return `${(value / 1024 ** 2).toFixed(1)} MiB`;
    return `${(value / 1024 ** 3).toFixed(2)} GiB`;
  }
</script>

<svelte:head><title>Resources · Intervalis</title></svelte:head>

<div class="page-heading">
  <div><p class="eyebrow">Administration</p><h1>Resource policy</h1><p class="page-description">Inspect admission guardrails and live Runner telemetry.</p></div>
  <button class="button quiet" onclick={refresh} disabled={loading || refreshing}>{refreshing ? 'Refreshing…' : 'Refresh'}</button>
</div>

{#if error}<section class="feedback error-panel" role="alert"><Icon className="feedback-icon" name="alert-triangle" size="sm"/><div><h2>Resource diagnostics unavailable</h2><p>{error}</p></div><button class="button quiet" onclick={refresh}>Try again</button></section>
{:else if loading}<div class="loading-state" role="status"><span class="spinner" aria-hidden="true"></span><span>Loading resource policy</span></div>
{:else if policy}
  <section class="resource-status" aria-labelledby="admission-heading">
    <div class="resource-status-heading"><div><h2 id="admission-heading">Admission policy <span class="status-pill">{policy.policy_version}</span></h2><p>Conservative implementation defaults. Core execution is {policy.execution_enabled ? 'enabled' : 'disabled'}.</p></div></div>
    <div class="resource-status-values">
      <div><span>Default per task</span><strong>{bytes(policy.policy.default_attempt_memory_bytes)} · {policy.policy.default_attempt_cpu_cores.toFixed(2)} CPU</strong></div>
      <div><span>Maximum per task</span><strong>{bytes(policy.policy.max_attempt_memory_bytes)} · {policy.policy.max_attempt_cpu_cores.toFixed(2)} CPU</strong></div>
      <div><span>Aggregate reservation</span><strong>{bytes(policy.policy.max_aggregate_memory_bytes)} · {policy.policy.max_aggregate_cpu_cores.toFixed(2)} CPU</strong></div>
      <div><span>Concurrent tasks</span><strong>{policy.policy.max_concurrent_tasks}</strong></div>
      <div><span>Host headroom</span><strong>{bytes(policy.policy.memory_headroom_bytes)} or {(policy.policy.memory_headroom_fraction * 100).toFixed(0)}% memory · {policy.policy.cpu_headroom_cores.toFixed(2)} CPU</strong></div>
      <div><span>Host load guard</span><strong>{policy.policy.max_host_load_per_cpu.toFixed(2)} load per CPU</strong></div>
      <div><span>Host pressure checks</span><strong>{[policy.policy.require_host_memory_pressure && 'memory', policy.policy.require_host_cpu_pressure && 'CPU', policy.policy.require_host_io_pressure && 'I/O'].filter(Boolean).join(', ') || 'None'}</strong></div>
      <div><span>Pressure thresholds (PSI avg10)</span><strong>Memory {policy.policy.max_memory_psi_some_avg10}% some / {policy.policy.max_memory_psi_full_avg10}% full · CPU {policy.policy.max_cpu_psi_some_avg10}% · I/O {policy.policy.max_io_psi_some_avg10}%</strong></div>
    </div>
    <p class="resource-status-message">Policy is deployment-managed and read-only in this release. Ordinary task authors receive system-managed resource allocation; the shared-host target remains conditional on workload-specific acceptance.</p>
  </section>
  <section class="resource-status" aria-labelledby="telemetry-heading">
    <div class="resource-status-heading"><div><h2 id="telemetry-heading">Runner diagnostics</h2><p>Reported capacity and admission condition for registered Runners.</p></div></div>
    <p class="resource-status-message">Storage readings cover only the filesystem at a Runner's explicitly mounted Docker data-root. A configured free-space reserve blocks admission when its reading is unavailable or below the reserve. Intervalis does not inspect other host paths or remove images.</p>
    {#if !runners.length}<p class="resource-status-message">No Runner has been registered.</p>
    {:else}{#each runners as runner (runner.id)}
      {@const status = runner.resource_status}
      {@const storageTelemetry = runner.status_stale ? 'stale' : (status?.storage_telemetry ?? 'unavailable')}
      <article class="resource-runner-diagnostic">
        <h3>{runner.name} <span class="muted-value">{runner.id}</span></h3>
        {#if !status}<p class="resource-status-message">{runner.enabled ? 'No resource report has been received.' : 'Runner is disabled.'} Docker data-root free space is unavailable; no configured reserve was reported.</p>
        {:else}<div class="resource-status-values">
          <div><span>Profile</span><strong>{status.profile}</strong></div>
          <div><span>Telemetry</span><strong class:warning-text={runner.status_stale || status.telemetry !== 'healthy'}>{runner.status_stale ? 'stale' : status.telemetry}</strong></div>
          <div><span>Effective memory capacity</span><strong>{bytes(status.effective_memory_free_bytes)}</strong></div>
          <div><span>Effective CPU capacity</span><strong>{status.effective_cpu_cores.toFixed(2)} cores</strong></div>
          <div><span>Docker data-root free space</span><strong class:warning-text={storageTelemetry !== 'available'}>{storageTelemetry === 'available' ? storageBytes(status.docker_root_free_bytes) : storageTelemetry}</strong></div>
          <div><span>Configured free-space reserve</span><strong>{status.minimum_docker_free_bytes > 0 ? storageBytes(status.minimum_docker_free_bytes) : 'Not configured'}</strong></div>
          <div><span>Admission wait reason</span><strong>{status.wait_reason || 'None reported'}</strong></div>
        </div><p class="resource-status-updated">Updated {timeLabel(status.updated_at)}</p>{/if}
      </article>
    {/each}{/if}
  </section>
{/if}
