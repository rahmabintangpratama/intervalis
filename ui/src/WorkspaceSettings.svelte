<script lang="ts">
  import { ApiError, type IntervalisApi, type WorkspaceRecord } from './lib/api';
  import Icon from './lib/Icon.svelte';

  export let api: IntervalisApi;
  export let workspace: WorkspaceRecord;
  export let onSaved: (workspace: WorkspaceRecord) => void;
  export let onConnect: () => void;

  let name = workspace.name;
  let saving = false;
  let error = '';
  let success = '';

  async function save(event: SubmitEvent) {
    event.preventDefault();
    const nextName = name.trim();
    if (!nextName || nextName.length > 120) {
      error = 'Workspace name must contain 1 to 120 characters.';
      return;
    }
    saving = true;
    error = '';
    success = '';
    try {
      const updated = await api.renameWorkspace(workspace.id, nextName);
      onSaved(updated);
      name = updated.name;
      success = 'Workspace name updated.';
    } catch (value) {
      error = value instanceof Error ? value.message : 'Workspace settings could not be saved.';
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { saving = false; }
  }
</script>

<svelte:head><title>Workspace settings · Intervalis</title></svelte:head>

<div class="page-heading">
  <div><p class="eyebrow">Workspace settings</p><h1>{workspace.name}</h1><p class="page-description">Update the name shown to workspace members. IDs and execution history remain unchanged.</p></div>
</div>
<form class="workspace-settings-panel" onsubmit={save}>
  <div class="workspace-settings-heading"><Icon name="settings" size="sm"/><div><h2>Workspace name</h2><p>Workspace UUID <code>{workspace.id}</code></p></div></div>
  <label for="workspace-settings-name">Name</label>
  <input id="workspace-settings-name" class="text-input" bind:value={name} maxlength="120" autocomplete="off" required disabled={saving} />
  {#if error}<p class="form-error" role="alert">{error}</p>{/if}
  {#if success}<p class="success-message" role="status">{success}</p>{/if}
  <div class="workspace-settings-actions"><button type="submit" class="button primary" disabled={saving || !name.trim() || name.trim() === workspace.name}>{saving ? 'Saving…' : 'Save workspace name'}</button></div>
</form>

<style>
  .workspace-settings-panel { display: grid; gap: 11px; width: min(100%, 620px); border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 18px; }
  .workspace-settings-heading { display: flex; align-items: flex-start; gap: 10px; margin-bottom: 4px; }
  .workspace-settings-heading h2 { margin: 0; font-size: 14px; font-weight: 600; }
  .workspace-settings-heading p { margin: 5px 0 0; color: var(--muted); font-size: 11px; }
  .workspace-settings-heading code { overflow-wrap: anywhere; }
  .workspace-settings-panel label { font-size: 12px; font-weight: 550; }
  .workspace-settings-actions { display: flex; justify-content: flex-end; margin-top: 3px; }
  @media (max-width: 680px) { .workspace-settings-panel { padding: 14px; } .workspace-settings-actions .button { width: 100%; } }
</style>
