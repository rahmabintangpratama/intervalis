<script lang="ts">
  import { onMount } from 'svelte';
  import IdentifierValue from './IdentifierValue.svelte';
  import Icon from './lib/Icon.svelte';
  import {
    ApiError, type IntervalisApi, type WorkspaceConnectionRecord, type WorkspaceSecretRecord
  } from './lib/api';
  import { timeLabel } from './lib/format';

  export let api: IntervalisApi;
  export let canOperate = false;
  export let onConnect: () => void;
  export let authRevision = 0;

  let initialized = false;
  let seenAuthRevision = -1;
  let loading = true;
  let listLoading = false;
  let secretLoading = false;
  let error = '';
  let notice = '';
  let connections: WorkspaceConnectionRecord[] = [];
  let secrets: WorkspaceSecretRecord[] = [];
  let selectedID = '';
  let connectionName = '';
  let connectionDescription = '';
  let secretName = '';
  let secretValue = '';
  let savingConnection = false;
  let savingSecret = false;
  let pendingConnectionID = '';
  let pendingSecretName = '';

  $: selectedConnection = connections.find((item) => item.id === selectedID) ?? null;
  $: if (initialized && authRevision !== seenAuthRevision) {
    seenAuthRevision = authRevision;
    void load();
  }

  onMount(() => {
    initialized = true;
    seenAuthRevision = authRevision;
    void load();
  });

  function message(value: unknown): string {
    return value instanceof Error ? value.message : 'An unexpected error occurred.';
  }

  async function loadSecrets(id: string) {
    secretLoading = true;
    error = '';
    try {
      const items = await api.listConnectionSecrets(id);
      if (selectedID === id) secrets = items;
    } catch (value) {
      error = message(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally {
      if (selectedID === id) secretLoading = false;
    }
  }

  async function load() {
    listLoading = true;
    loading = connections.length === 0;
    error = '';
    try {
      const items = await api.listConnections();
      connections = items;
      if (!items.some((item) => item.id === selectedID)) selectedID = items[0]?.id ?? '';
      if (selectedID) await loadSecrets(selectedID);
      else secrets = [];
    } catch (value) {
      error = message(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally {
      listLoading = false;
      loading = false;
    }
  }

  async function selectConnection(id: string) {
    selectedID = id;
    secrets = [];
    notice = '';
    await loadSecrets(id);
  }

  async function createConnection(event: SubmitEvent) {
    event.preventDefault();
    if (savingConnection) return;
    savingConnection = true;
    error = '';
    notice = '';
    try {
      const created = await api.createConnection({ name: connectionName.trim(), description: connectionDescription.trim() });
      connectionName = '';
      connectionDescription = '';
      connections = [...connections, created].sort((a, b) => a.name.localeCompare(b.name));
      selectedID = created.id;
      secrets = [];
      notice = 'Connection created.';
    } catch (value) {
      error = message(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { savingConnection = false; }
  }

  async function toggleConnection(connection: WorkspaceConnectionRecord) {
    if (pendingConnectionID) return;
    pendingConnectionID = connection.id;
    error = '';
    notice = '';
    try {
      const updated = await api.setConnectionEnabled(connection.id, !connection.enabled);
      connections = connections.map((item) => item.id === updated.id ? updated : item);
      notice = updated.enabled ? 'Connection enabled.' : 'Connection disabled.';
    } catch (value) {
      error = message(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { pendingConnectionID = ''; }
  }

  async function saveSecret(event: SubmitEvent) {
    event.preventDefault();
    if (!selectedConnection || !canOperate || savingSecret) return;
    const name = secretName.trim();
    const value = secretValue;
    if (!/^[A-Z][A-Z0-9_]{0,127}$/.test(name)) {
      error = 'Use an uppercase secret name, such as API_TOKEN. Names may contain letters, numbers, and underscores.';
      return;
    }
    if (!value) {
      error = 'Enter a secret value.';
      return;
    }

    // Clear the bound input immediately. The value is sent once and never retained
    // in component state, local storage, success copy, or the returned metadata.
    secretValue = '';
    savingSecret = true;
    error = '';
    notice = '';
    try {
      const metadata = await api.putConnectionSecret(selectedConnection.id, name, value);
      if (selectedID === selectedConnection.id) {
        secrets = [...secrets.filter((item) => item.name !== metadata.name), metadata]
          .sort((a, b) => a.name.localeCompare(b.name));
      }
      secretName = '';
      notice = `Secret ${metadata.name} saved as version ${metadata.current_version}. The value is not available to view.`;
    } catch (failure) {
      const detail = message(failure);
      error = value && detail.includes(value) ? 'Could not save secret. The value was cleared; check Core configuration and try again.' : detail;
      if (failure instanceof ApiError && failure.status === 401) onConnect();
    } finally { savingSecret = false; }
  }

  async function toggleSecret(secret: WorkspaceSecretRecord) {
    if (!selectedConnection || pendingSecretName) return;
    const connectionID = selectedConnection.id;
    pendingSecretName = secret.name;
    error = '';
    notice = '';
    try {
      const updated = await api.setConnectionSecretEnabled(connectionID, secret.name, !secret.enabled);
      if (selectedID === connectionID) secrets = secrets.map((item) => item.id === updated.id ? updated : item);
      notice = updated.enabled ? `Secret ${updated.name} enabled.` : `Secret ${updated.name} disabled.`;
    } catch (value) {
      error = message(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { pendingSecretName = ''; }
  }
</script>

<svelte:head><title>Connections · Intervalis</title></svelte:head>

<div class="page-heading">
  <div><p class="eyebrow">Workspace configuration</p><h1>Connections</h1><p class="page-description">Manage reusable connection records and encrypted secret metadata for this workspace.</p></div>
  <button class="button quiet" type="button" onclick={() => void load()} disabled={listLoading}><Icon name="refresh" size="sm" />{listLoading ? 'Refreshing…' : 'Refresh'}</button>
</div>

<section class="connection-runtime-note" aria-labelledby="connection-runtime-title">
  <Icon name="info" size="sm" />
  <div><h2 id="connection-runtime-title">Secrets can be bound to workflow tasks</h2><p>Task bindings pin the current secret version for each run. Core delivers values to Runner over TLS, writes them to the attempt's temporary files, and redacts exact values from captured output before saving logs. The value is never returned to the browser.</p></div>
</section>

{#if error}<p class="connection-feedback error-text" role="alert">{error}</p>{/if}
{#if notice}<p class="connection-feedback success-text" role="status">{notice}</p>{/if}

{#if loading}
  <div class="loading-state" role="status"><span class="spinner" aria-hidden="true"></span><span>Loading workspace connections</span></div>
{:else}
  <div class="connections-layout">
    <section class="connections-list-panel" aria-labelledby="connections-list-title">
      <div class="connections-section-heading"><div><h2 id="connections-list-title">Connections</h2><span>{connections.length} {connections.length === 1 ? 'connection' : 'connections'}</span></div></div>
      {#if !connections.length}
        <div class="connections-empty"><h3>No connections yet</h3><p>Create a named record, then add encrypted secret values to it.</p></div>
      {:else}
        <div class="connections-list" role="list" aria-label="Workspace connections">
          {#each connections as connection (connection.id)}
            <article class="connection-list-item" class:selected={selectedID === connection.id}>
              <button type="button" class="connection-select" aria-current={selectedID === connection.id ? 'true' : undefined} onclick={() => void selectConnection(connection.id)}>
                <span class="connection-name">{connection.name}</span>
                <span class="connection-summary">{connection.description || 'No description'}</span>
                <span class="connection-state" class:disabled={!connection.enabled}>{connection.enabled ? 'Enabled' : 'Disabled'}</span>
              </button>
            </article>
          {/each}
        </div>
      {/if}
      {#if canOperate}
        <form class="connection-create" onsubmit={createConnection}>
          <h3>Create connection</h3>
          <div class="field"><label for="connection-name">Name</label><input id="connection-name" class="text-input" bind:value={connectionName} maxlength="120" required /></div>
          <div class="field"><label for="connection-description">Description <span class="optional-label">Optional</span></label><textarea id="connection-description" class="text-input connection-description-input" bind:value={connectionDescription} maxlength="1000" rows="3"></textarea></div>
          <button class="button primary" type="submit" disabled={savingConnection}>{savingConnection ? 'Creating…' : 'Create connection'}</button>
        </form>
      {/if}
    </section>

    <section class="connection-detail-panel" aria-labelledby="connection-detail-title" aria-live="polite">
      {#if !selectedConnection}
        <div class="connections-empty detail-empty"><h2 id="connection-detail-title">Select a connection</h2><p>Choose a connection to inspect its secret names and version metadata.</p></div>
      {:else}
        <div class="connection-detail-heading">
          <div><p class="eyebrow">Connection</p><h2 id="connection-detail-title">{selectedConnection.name}</h2><p>{selectedConnection.description || 'No description provided.'}</p></div>
          {#if canOperate}<button type="button" class="button quiet compact" onclick={() => void toggleConnection(selectedConnection)} disabled={pendingConnectionID === selectedConnection.id}>{pendingConnectionID === selectedConnection.id ? 'Updating…' : selectedConnection.enabled ? 'Disable' : 'Enable'}</button>{/if}
        </div>
        <div class="connection-id"><span class="eyebrow">Connection ID</span><IdentifierValue value={selectedConnection.id} label="Connection ID" /></div>
        <div class="secrets-heading"><div><h3>Secrets</h3><p>Only names, versions, and enabled state are returned. Secret values cannot be viewed after saving.</p></div><span class="eyebrow">{secrets.length} {secrets.length === 1 ? 'secret' : 'secrets'}</span></div>
        {#if secretLoading}
          <p class="secret-loading" role="status">Loading secret metadata…</p>
        {:else if secrets.length === 0}
          <p class="secret-empty">No secrets have been added to this connection.</p>
        {:else}
          <div class="secret-list" aria-label="Secret metadata">
            {#each secrets as secret (secret.id)}
              <article class="secret-row">
                <div class="secret-identity"><strong>{secret.name}</strong><span>Version {secret.current_version} · Updated {timeLabel(secret.updated_at)}</span></div>
                <span class="connection-state" class:disabled={!secret.enabled}>{secret.enabled ? 'Enabled' : 'Disabled'}</span>
                {#if canOperate}<button type="button" class="button quiet compact" onclick={() => void toggleSecret(secret)} disabled={pendingSecretName === secret.name || !selectedConnection.enabled}>{pendingSecretName === secret.name ? 'Updating…' : secret.enabled ? 'Disable' : 'Enable'}</button>{/if}
              </article>
            {/each}
          </div>
        {/if}
        {#if canOperate}
          <form class="secret-form" onsubmit={saveSecret}>
            <h3>Set or rotate a secret</h3>
            <p>Values are encrypted by Core and never returned by the API. Saving an existing name creates a new version.</p>
            <div class="secret-form-fields">
              <div class="field"><label for="secret-name">Secret name</label><input id="secret-name" class="text-input mono" bind:value={secretName} maxlength="128" autocomplete="off" autocapitalize="characters" spellcheck="false" placeholder="API_TOKEN" required /></div>
              <div class="field"><label for="secret-value">Secret value</label><input id="secret-value" class="text-input" type="password" bind:value={secretValue} autocomplete="off" spellcheck="false" required disabled={!selectedConnection.enabled} /><small>The value clears as soon as you submit. It cannot be retrieved later.</small></div>
            </div>
            <button class="button primary" type="submit" disabled={savingSecret || !selectedConnection.enabled}>{savingSecret ? 'Saving…' : 'Save secret'}</button>
          </form>
        {/if}
        <p class="connection-timestamps">Created {timeLabel(selectedConnection.created_at)} · Updated {timeLabel(selectedConnection.updated_at)}</p>
      {/if}
    </section>
  </div>
{/if}

<style>
  .connection-runtime-note { display: flex; align-items: flex-start; gap: 10px; margin: 0 0 16px; border-left: 2px solid var(--warning); background: var(--surface-raised); padding: 12px 14px; color: var(--ink); }
  .connection-runtime-note :global(svg) { flex: none; margin-top: 2px; color: var(--warning); }
  .connection-runtime-note h2 { margin: 0; font-size: 13px; font-weight: 600; }
  .connection-runtime-note p { margin: 4px 0 0; color: var(--muted); font-size: 12px; line-height: 1.5; }
  .connection-feedback { margin: 0 0 14px; font-size: 12px; }
  .connection-feedback.error-text { color: var(--danger); }
  .connection-feedback.success-text { color: var(--success); }
  .connections-layout { display: grid; grid-template-columns: minmax(260px, .72fr) minmax(0, 1.6fr); gap: 16px; align-items: start; }
  .connections-list-panel, .connection-detail-panel { min-width: 0; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface-raised); padding: 16px; }
  .connections-section-heading, .secrets-heading { display: flex; align-items: baseline; justify-content: space-between; gap: 12px; }
  .connections-section-heading h2, .secrets-heading h3 { margin: 0; font-size: 14px; font-weight: 600; }
  .connections-section-heading span, .secrets-heading > span { color: var(--muted); font-size: 11px; }
  .connections-list { display: grid; margin: 12px -16px 0; border-top: 1px solid var(--line); }
  .connection-list-item { min-width: 0; border-bottom: 1px solid var(--line); }
  .connection-list-item.selected { background: color-mix(in srgb, var(--accent) 7%, transparent); }
  .connection-select { display: grid; width: 100%; min-height: 64px; gap: 4px; border: 0; border-left: 2px solid transparent; background: transparent; padding: 10px 14px; color: inherit; text-align: left; cursor: pointer; }
  .connection-list-item.selected .connection-select { border-left-color: var(--accent); }
  .connection-select:hover { background: color-mix(in srgb, var(--accent) 5%, transparent); }
  .connection-select:focus-visible { outline: 2px solid var(--accent); outline-offset: -2px; }
  .connection-name { min-width: 0; font-size: 13px; font-weight: 550; overflow-wrap: anywhere; }
  .connection-summary { min-width: 0; color: var(--muted); font-size: 11px; overflow-wrap: anywhere; }
  .connection-state { justify-self: start; border-radius: 3px; background: color-mix(in srgb, var(--success) 10%, transparent); padding: 2px 6px; color: var(--success); font-size: 10px; }
  .connection-state.disabled { background: color-mix(in srgb, var(--muted) 12%, transparent); color: var(--muted); }
  .connections-empty { padding: 14px 0; }
  .connections-empty h2, .connections-empty h3 { margin: 0 0 5px; font-size: 13px; font-weight: 550; }
  .connections-empty p { margin: 0; color: var(--muted); font-size: 12px; line-height: 1.5; }
  .connection-create, .secret-form { display: grid; gap: 12px; margin-top: 16px; border-top: 1px solid var(--line); padding-top: 16px; }
  .connection-create h3, .secret-form h3 { margin: 0; font-size: 13px; font-weight: 600; }
  .field { display: grid; gap: 5px; min-width: 0; }
  .field label { color: var(--muted); font-size: 11px; }
  .field small { color: var(--muted); font-size: 10px; line-height: 1.45; }
  .optional-label { color: var(--muted); font-size: 10px; }
  .connection-description-input { min-height: 64px; resize: vertical; }
  .connection-create .button, .secret-form > .button { justify-self: start; }
  .connection-detail-heading { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; }
  .connection-detail-heading h2 { margin: 2px 0 0; font-size: 18px; font-weight: 600; overflow-wrap: anywhere; }
  .connection-detail-heading p:last-child { margin: 5px 0 0; color: var(--muted); font-size: 12px; overflow-wrap: anywhere; }
  .connection-id { display: grid; gap: 5px; margin: 15px 0; border-block: 1px solid var(--line); padding: 10px 0; }
  .connection-id :global(.identifier-value) { min-width: 0; }
  .secrets-heading { align-items: flex-start; margin: 0 0 10px; }
  .secrets-heading p, .secret-form > p { margin: 4px 0 0; color: var(--muted); font-size: 11px; line-height: 1.45; }
  .secret-list { display: grid; border-top: 1px solid var(--line); }
  .secret-row { display: grid; grid-template-columns: minmax(0, 1fr) auto auto; align-items: center; gap: 10px; min-width: 0; border-bottom: 1px solid var(--line); padding: 9px 0; }
  .secret-identity { display: grid; min-width: 0; gap: 3px; }
  .secret-identity strong { font: 12px/1.4 var(--code); overflow-wrap: anywhere; }
  .secret-identity span, .secret-loading, .secret-empty, .connection-timestamps { color: var(--muted); font-size: 10px; }
  .secret-loading, .secret-empty { margin: 0; padding: 9px 0; }
  .secret-form-fields { display: grid; grid-template-columns: minmax(130px, .65fr) minmax(0, 1fr); gap: 12px; }
  .connection-timestamps { margin: 15px 0 0; border-top: 1px solid var(--line); padding-top: 10px; }
  @media (max-width: 820px) {
    .connections-layout { grid-template-columns: minmax(220px, .8fr) minmax(0, 1.2fr); gap: 12px; }
    .connections-list-panel, .connection-detail-panel { padding: 13px; }
    .connections-list { margin-inline: -13px; }
  }
  @media (max-width: 640px) {
    .connections-layout { grid-template-columns: minmax(0, 1fr); }
    .connections-list-panel, .connection-detail-panel { padding: 14px; }
    .connections-list { margin-inline: -14px; }
    .secret-form-fields { grid-template-columns: minmax(0, 1fr); }
  }
  @media (max-width: 420px) {
    .secret-row { grid-template-columns: minmax(0, 1fr) auto; }
    .secret-row .connection-state { grid-column: 1; grid-row: 2; }
    .secret-row .button { grid-column: 2; grid-row: 1 / 3; }
    .connection-detail-heading { flex-direction: column; }
  }
</style>
