<script lang="ts">
  import { onMount } from 'svelte';
  import IdentifierValue from './IdentifierValue.svelte';
  import Icon from './lib/Icon.svelte';
  import { ApiError, type AuditEvent, type IntervalisApi } from './lib/api';
  import { timeLabel } from './lib/format';

  export let api: IntervalisApi;
  export let onConnect: () => void;

  let events: AuditEvent[] = [];
  let loading = true;
  let error = '';
  let query = '';

  onMount(() => { void load(); });

  async function load(search = query) {
    loading = true;
    error = '';
    try { events = await api.listWorkspaceAuditEvents(100, search.trim()); }
    catch (value) {
      error = value instanceof Error ? value.message : 'Could not load workspace audit history.';
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { loading = false; }
  }

  function search(event: SubmitEvent) {
    event.preventDefault();
    void load(query);
  }
</script>

<svelte:head><title>Workspace audit · Intervalis</title></svelte:head>

<div class="page-heading">
  <div><p class="eyebrow">Workspace operations</p><h1>Audit history</h1><p class="page-description">Recent changes recorded for this workspace.</p></div>
  <button class="button quiet" type="button" onclick={() => void load(query)} disabled={loading}><Icon name="refresh" size="sm" />Refresh</button>
</div>

<form class="audit-search" onsubmit={search} role="search">
  <label for="audit-search">Search audit events</label>
  <div><input id="audit-search" class="text-input" bind:value={query} maxlength="120" placeholder="Action, actor, target, or details" disabled={loading} /><button class="button primary" type="submit" disabled={loading}>{loading ? 'Searching…' : 'Search'}</button></div>
</form>

{#if error}<div class="audit-feedback" role="alert"><Icon name="alert-triangle" size="sm" />{error}</div>{/if}
{#if loading}<div class="loading-state" role="status"><span class="spinner" aria-hidden="true"></span><span>Loading workspace events</span></div>
{:else if !events.length}<div class="audit-empty"><h2>{query.trim() ? 'No matching events' : 'No workspace events'}</h2><p>{query.trim() ? 'Try a different term or clear the search.' : 'Membership and resource changes will appear here when recorded.'}</p></div>
{:else}
  <section class="audit-panel" aria-label="Workspace audit events">
    {#each events as event (event.id)}
      <article class="audit-row">
        <div class="audit-main"><strong>{event.action.replaceAll('.', ' ')}</strong><span>{event.actor_email || 'System'}</span></div>
        <div class="audit-target"><span>{event.target_type}</span><IdentifierValue value={event.target_id || '—'} label="Audit target ID" /></div>
        <time datetime={event.created_at}>{timeLabel(event.created_at)}</time>
        {#if Object.keys(event.details ?? {}).length}
          <details class="audit-details">
            <summary>Event details</summary>
            <pre>{JSON.stringify(event.details, null, 2)}</pre>
          </details>
        {/if}
      </article>
    {/each}
  </section>
{/if}

<style>
  .audit-panel { min-width: 0; border-top: 1px solid var(--line); }
  .audit-search { display: grid; gap: 6px; margin-bottom: 16px; }
  .audit-search label { color: var(--muted); font-size: 11px; }
  .audit-search > div { display: flex; gap: 8px; }
  .audit-search input { min-width: 0; flex: 1; }
  .audit-row { display: grid; grid-template-columns: minmax(0, 1fr) minmax(140px, .8fr) minmax(120px, auto); align-items: center; gap: 16px; min-width: 0; border-bottom: 1px solid var(--line); padding: 13px 2px; }
  .audit-main, .audit-target { display: grid; min-width: 0; gap: 4px; }
  .audit-main strong { color: var(--ink); font-size: 12px; font-weight: 550; text-transform: capitalize; overflow-wrap: anywhere; }
  .audit-main span, .audit-target > span, .audit-row time { color: var(--muted); font-size: 11px; }
  .audit-target :global(.identifier-value) { min-width: 0; }
  .audit-row time { text-align: right; white-space: nowrap; }
  .audit-details { grid-column: 1 / -1; min-width: 0; color: var(--muted); font-size: 11px; }
  .audit-details summary { width: fit-content; cursor: pointer; }
  .audit-details summary:focus-visible { outline: 2px solid var(--accent); outline-offset: 3px; }
  .audit-details pre { max-width: 100%; max-height: 240px; overflow: auto; margin: 8px 0 0; border-left: 2px solid var(--line); padding: 7px 10px; color: var(--ink); font: 11px/1.5 var(--code); white-space: pre-wrap; overflow-wrap: anywhere; }
  .audit-feedback { display: flex; align-items: flex-start; gap: 8px; margin-bottom: 14px; color: var(--danger); font-size: 12px; }
  .audit-empty { border-top: 1px solid var(--line); padding: 18px 2px; }
  .audit-empty h2 { margin: 0 0 5px; font-size: 13px; font-weight: 550; }
  .audit-empty p { margin: 0; color: var(--muted); font-size: 12px; }
  @media (max-width: 600px) {
    .audit-search > div { align-items: stretch; }
    .audit-search .button { flex: 0 0 auto; }
    .audit-row { grid-template-columns: minmax(0, 1fr) auto; gap: 8px 12px; }
    .audit-main { grid-column: 1 / -1; }
    .audit-row time { text-align: left; }
  }
</style>
