<script lang="ts">
  import { ApiError, type IntervalisApi, type WorkspaceRecord } from './lib/api';
  import Icon from './lib/Icon.svelte';
  import ConfirmDialog from './ConfirmDialog.svelte';

  export let api: IntervalisApi;
  export let workspace: WorkspaceRecord;
  export let onSaved: (workspace: WorkspaceRecord) => void;
  export let onDeleted: (workspaceID: string) => void | Promise<void>;
  export let onConnect: () => void;

  let name = workspace.name;
  let saving = false;
  let error = '';
  let success = '';
  let deleteOpen = false;
  let deletePending = false;
  let deleteError = '';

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

  async function removeWorkspace() {
    if (deletePending) return;
    deletePending = true;
    deleteError = '';
    try {
      await api.deleteWorkspace(workspace.id);
      deleteOpen = false;
      await onDeleted(workspace.id);
    } catch (value) {
      deleteError = value instanceof ApiError && value.status === 409 && value.message.toLowerCase().includes('default workspace')
        ? 'The default workspace is required by the installation and cannot be deleted.'
        : value instanceof ApiError && value.status === 409
          ? 'This workspace still contains data. Remove its scripts, workflows, schedules, runs, connections, secrets, and artifacts before deleting it.'
        : value instanceof Error ? value.message : 'Workspace could not be deleted.';
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { deletePending = false; }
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

<section class="workspace-delete-panel" aria-labelledby="workspace-delete-title">
  <div><p class="eyebrow">Workspace lifecycle</p><h2 id="workspace-delete-title">Delete workspace</h2><p>A workspace can be deleted only when it has no scripts, workflows, schedules, runs, connections, secrets, or artifacts. Memberships are removed; its audit history is retained in instance history.</p></div>
  {#if workspace.is_default}
    <p class="workspace-delete-locked" role="status">The default workspace is required by this installation and cannot be deleted.</p>
  {:else}
    <button type="button" class="button danger-outline" onclick={() => { deleteError = ''; deleteOpen = true; }} disabled={saving}>Delete workspace</button>
  {/if}
</section>

<ConfirmDialog
  open={deleteOpen}
  title="Delete this workspace?"
  description="Only an empty workspace can be deleted. Intervalis keeps the audit history and removes the workspace membership links."
  resource={workspace.name}
  consequence="Deleting a workspace cannot be undone. Workspaces with any resources will be rejected and left unchanged."
  confirmLabel="Delete workspace"
  destructive={true}
  pending={deletePending}
  error={deleteError}
  onconfirm={removeWorkspace}
  oncancel={() => { if (!deletePending) { deleteOpen = false; deleteError = ''; } }}
/>

<style>
  .workspace-settings-panel { display: grid; gap: 11px; width: min(100%, 620px); border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 18px; }
  .workspace-settings-heading { display: flex; align-items: flex-start; gap: 10px; margin-bottom: 4px; }
  .workspace-settings-heading h2 { margin: 0; font-size: 14px; font-weight: 600; }
  .workspace-settings-heading p { margin: 5px 0 0; color: var(--muted); font-size: 11px; }
  .workspace-settings-heading code { overflow-wrap: anywhere; }
  .workspace-settings-panel label { font-size: 12px; font-weight: 550; }
  .workspace-settings-actions { display: flex; justify-content: flex-end; margin-top: 3px; }
  .workspace-delete-panel { display: flex; flex-wrap: wrap; align-items: end; justify-content: space-between; gap: 16px; width: min(100%, 620px); margin-top: 20px; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 18px; }
  .workspace-delete-panel > div { max-width: 440px; }
  .workspace-delete-panel h2 { margin: 4px 0 7px; font-size: 14px; font-weight: 600; }
  .workspace-delete-panel p:not(.eyebrow) { margin: 0; color: var(--muted); font-size: 12px; line-height: 1.5; }
  .workspace-delete-panel .workspace-delete-locked { border-left: 2px solid var(--line); padding: 7px 10px; }
  .button.danger-outline { border-color: color-mix(in srgb, var(--danger) 45%, var(--line)); color: var(--danger); }
  .button.danger-outline:hover:not(:disabled) { background: color-mix(in srgb, var(--danger) 8%, var(--surface)); }
  @media (max-width: 680px) { .workspace-settings-panel { padding: 14px; } .workspace-settings-actions .button { width: 100%; } }
  @media (max-width: 680px) { .workspace-delete-panel { align-items: stretch; flex-direction: column; padding: 14px; } .workspace-delete-panel .button { width: 100%; min-height: 44px; } }
</style>
