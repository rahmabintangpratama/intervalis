<script lang="ts">
  import { onMount } from 'svelte';
  import { ApiError, type IntervalisApi, type WorkflowRunHistoryRecord } from './lib/api';
  import { elapsed, stateLabel, timeLabel } from './lib/format';

  export let api: IntervalisApi;
  export let navigate: (path: string) => void;
  export let onConnect: () => void;

  const pageSize = 25;
  const states = ['queued', 'running', 'succeeded', 'failed', 'cancel_requested', 'cancelled', 'unknown'];
  let searchText = '';
  let appliedSearch = '';
  let selectedState = '';
  let appliedState = '';
  let items: WorkflowRunHistoryRecord[] = [];
  let nextCursor: string | null = null;
  let loading = true;
  let loadingMore = false;
  let error = '';
  let requestGeneration = 0;

  onMount(() => { void refresh(); });

  async function refresh(event?: SubmitEvent) {
    event?.preventDefault();
    const generation = ++requestGeneration;
    loading = true;
    loadingMore = false;
    error = '';
    const nextSearch = searchText.trim();
    const nextState = selectedState;
    try {
      const page = await api.listWorkflowRuns({ limit: pageSize, q: nextSearch, state: nextState });
      if (generation !== requestGeneration) return;
      items = page.items;
      nextCursor = page.nextCursor;
      appliedSearch = nextSearch;
      appliedState = nextState;
    } catch (value) {
      if (generation !== requestGeneration) return;
      error = errorMessage(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally {
      if (generation === requestGeneration) loading = false;
    }
  }

  async function loadMore() {
    if (!nextCursor || loadingMore) return;
    const generation = requestGeneration;
    const cursor = nextCursor;
    const search = appliedSearch;
    const state = appliedState;
    loadingMore = true;
    error = '';
    try {
      const page = await api.listWorkflowRuns({ limit: pageSize, cursor, q: search, state });
      if (generation !== requestGeneration || cursor !== nextCursor) return;
      const existing = new Set(items.map((item) => item.id));
      items = [...items, ...page.items.filter((item) => !existing.has(item.id))];
      nextCursor = page.nextCursor;
    } catch (value) {
      if (generation !== requestGeneration) return;
      error = errorMessage(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally {
      if (generation === requestGeneration) loadingMore = false;
    }
  }

  function errorMessage(value: unknown) {
    return value instanceof Error ? value.message : 'Workflow run history could not be loaded.';
  }

  function runEnd(item: WorkflowRunHistoryRecord) {
    return item.finished_at ?? undefined;
  }
</script>

<svelte:head><title>Workflow runs · Intervalis</title></svelte:head>

<div class="workflow-history-center">
  <div class="page-heading">
    <div><p class="eyebrow">Execution history</p><h1>Workflow runs</h1><p class="page-description">Find workflow executions across manual, scheduled, and backfill runs in this workspace.</p></div>
    <button class="button quiet" type="button" onclick={() => void refresh()} disabled={loading}>Refresh</button>
  </div>

  <form class="workflow-history-filters" onsubmit={refresh} aria-label="Filter workflow runs">
    <label class="workflow-history-search" for="workflow-run-search">
      <span>Search workflows</span>
      <input id="workflow-run-search" class="text-input" type="search" bind:value={searchText} maxlength="120" placeholder="Name or workflow ID" />
    </label>
    <label class="workflow-history-state" for="workflow-run-state">
      <span>State</span>
      <select id="workflow-run-state" class="text-input" bind:value={selectedState}>
        <option value="">All states</option>
        {#each states as state}<option value={state}>{stateLabel(state)}</option>{/each}
      </select>
    </label>
    <div class="workflow-history-actions">
      <button class="button primary" type="submit" disabled={loading}>Search</button>
      {#if appliedSearch || appliedState}<button class="button quiet" type="button" onclick={() => { searchText = ''; selectedState = ''; void refresh(); }}>Clear</button>{/if}
    </div>
  </form>

  {#if error && !items.length}
    <section class="feedback error-panel" role="alert">
      <div><h2>Workflow runs could not be loaded</h2><p>{error}</p><p class="hint">Core API: <code>GET /api/v1/workflow-runs</code></p></div>
      <button class="button quiet" type="button" onclick={() => void refresh()}>Try again</button>
    </section>
  {:else if loading && !items.length}
    <div class="loading-state" role="status"><span class="spinner" aria-hidden="true"></span><span>Loading workflow runs</span></div>
  {:else if !items.length}
    <section class="empty-state">
      <div><p class="eyebrow">Workspace history</p><h2>{error ? 'Workflow run history unavailable' : appliedSearch || appliedState ? 'No matching workflow runs' : 'No workflow runs yet'}</h2><p>{error || (appliedSearch || appliedState ? 'Change the search or state filter and try again.' : 'Manual, scheduled, and backfilled workflow executions will appear here.')}</p></div>
      {#if error}<button class="button quiet" type="button" onclick={() => void refresh()}>Try again</button>
      {:else if appliedSearch || appliedState}<button class="button quiet" type="button" onclick={() => { searchText = ''; selectedState = ''; void refresh(); }}>Clear filters</button>{/if}
    </section>
  {:else}
    {#if error}<p class="workflow-history-stale" role="alert">The latest request failed. Showing the last results that loaded successfully. {error}</p>{/if}
    {#if loading}<p class="workflow-history-updating" role="status">Updating workflow run history…</p>{/if}
    {#if items.some((item) => item.state === 'unknown')}<p class="workflow-history-stale">Unknown outcome means completion could not be confirmed. Inspect the run and its attempt evidence before deciding whether to retry.</p>{/if}
    <div class="list-meta"><span>{items.length} {items.length === 1 ? 'workflow run' : 'workflow runs'}{nextCursor ? ' shown' : ''}</span><span>Newest first</span></div>
    <div class="run-table-wrap workflow-history-table-wrap">
      <table class="run-table workflow-history-table">
        <thead><tr><th scope="col">Workflow</th><th scope="col">State</th><th scope="col">Scheduled</th><th scope="col">Started</th><th scope="col">Duration</th><th scope="col"><span class="visually-hidden">Open</span></th></tr></thead>
        <tbody>{#each items as item (item.id)}
          <tr>
            <td data-label="Workflow">
              <div class="workflow-history-identity">
                <a class="workflow-history-name" href={'/workflow-runs/' + encodeURIComponent(item.id)} onclick={(event) => { event.preventDefault(); navigate('/workflow-runs/' + encodeURIComponent(item.id)); }}>{item.workflow_name}</a>
                <span class="mono workflow-history-id" title={item.id}>{item.id}</span>
                {#if item.rerun_of_id}<span class="workflow-history-lineage">Rerun of <span class="mono" title={item.rerun_of_id}>{item.rerun_of_id}</span></span>{/if}
              </div>
            </td>
            <td data-label="State"><span class="state-text" class:success={item.state === 'succeeded'} class:danger={item.state === 'failed'} class:running={['queued','running','cancel_requested'].includes(item.state)}><span class="state-dot"></span>{stateLabel(item.state)}</span></td>
            <td data-label="Scheduled">{timeLabel(item.scheduled_at)}</td>
            <td data-label="Started">{timeLabel(item.started_at)}</td>
            <td data-label="Duration">{elapsed(item.started_at ?? undefined, runEnd(item))}</td>
            <td class="row-action"><a href={'/workflow-runs/' + encodeURIComponent(item.id)} aria-label={'Open workflow run ' + item.id} onclick={(event) => { event.preventDefault(); navigate('/workflow-runs/' + encodeURIComponent(item.id)); }}>Inspect</a></td>
          </tr>
        {/each}</tbody>
      </table>
    </div>
    {#if nextCursor}<div class="workflow-history-pagination"><button class="button quiet" type="button" onclick={() => void loadMore()} disabled={loadingMore}>{loadingMore ? 'Loading…' : 'Load more workflow runs'}</button></div>{/if}
  {/if}
</div>

<style>
  .workflow-history-filters { display: grid; grid-template-columns: minmax(220px, 1fr) minmax(160px, 220px) auto; align-items: end; gap: 12px; margin: 0 0 16px; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 14px; }
  .workflow-history-filters label { display: grid; gap: 6px; min-width: 0; color: var(--muted); font-size: 11px; }
  .workflow-history-filters .text-input { width: 100%; min-width: 0; }
  .workflow-history-actions { display: flex; align-items: center; gap: 8px; }
  .workflow-history-table td { vertical-align: middle; }
  .workflow-history-identity { display: grid; min-width: 0; gap: 4px; }
  .workflow-history-name { overflow-wrap: anywhere; color: var(--ink); font-weight: 600; }
  .workflow-history-id, .workflow-history-lineage { max-width: 100%; overflow-wrap: anywhere; color: var(--muted); font-size: 10px; }
  .workflow-history-lineage { display: block; }
  .workflow-history-pagination { display: flex; justify-content: center; margin: 16px 0; }
  .workflow-history-stale { margin: 0 0 12px; border-left: 2px solid var(--warning); padding: 8px 11px; color: var(--muted); font-size: 12px; line-height: 1.5; }
  .workflow-history-updating { margin: 0 0 10px; color: var(--muted); font-size: 12px; }
  @media (max-width: 760px) {
    .workflow-history-filters { grid-template-columns: minmax(0, 1fr) minmax(120px, 0.7fr); }
    .workflow-history-actions { grid-column: 1 / -1; }
    .workflow-history-actions .button { flex: 1; }
    .workflow-history-table td:first-child { gap: 8px; align-items: flex-start; }
    .workflow-history-table td:first-child::before { flex: 0 0 72px; }
    .workflow-history-identity { flex: 1; }
  }
  @media (max-width: 420px) {
    .workflow-history-filters { grid-template-columns: minmax(0, 1fr); }
    .workflow-history-actions { grid-column: auto; }
  }
</style>
