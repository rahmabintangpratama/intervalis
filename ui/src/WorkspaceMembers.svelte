<script lang="ts">
  import { onMount } from 'svelte';
  import ConfirmDialog from './ConfirmDialog.svelte';
  import Icon from './lib/Icon.svelte';
  import { ApiError, type IntervalisApi, type WorkspaceMemberRecord } from './lib/api';

  export let api: IntervalisApi;
  export let workspaceID: string;
  export let onConnect: () => void;
  export let onClose: () => void;

  let members: WorkspaceMemberRecord[] = [];
  let loading = true;
  let saving = false;
  let savingID = '';
  let email = '';
  let role = 'editor';
  let error = '';
  let success = '';
  let removeTarget: WorkspaceMemberRecord | null = null;
  let removePending = false;
  let removeError = '';

  onMount(() => { void load(); });

  function message(value: unknown) { return value instanceof Error ? value.message : 'The operation could not be completed.'; }

  async function load() {
    loading = true;
    error = '';
    try { members = await api.listWorkspaceMembers(workspaceID); }
    catch (value) {
      error = message(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { loading = false; }
  }

  async function add(event: SubmitEvent) {
    event.preventDefault();
    if (saving) return;
    saving = true;
    error = '';
    success = '';
    try {
      await api.addWorkspaceMember(workspaceID, email.trim(), role);
      email = '';
      success = 'Workspace membership saved.';
      await load();
    } catch (value) {
      error = message(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { saving = false; }
  }

  async function changeRole(member: WorkspaceMemberRecord, nextRole: string) {
    if (nextRole === member.role || savingID) return;
    savingID = member.user_id;
    error = '';
    success = '';
    try {
      await api.updateWorkspaceMember(workspaceID, member.user_id, nextRole);
      members = members.map((item) => item.user_id === member.user_id ? { ...item, role: nextRole } : item);
      success = `Role updated for ${member.email}.`;
    } catch (value) {
      error = message(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
      await load();
    } finally { savingID = ''; }
  }

  async function remove() {
    if (!removeTarget || removePending) return;
    removePending = true;
    removeError = '';
    try {
      await api.removeWorkspaceMember(workspaceID, removeTarget.user_id);
      success = `Access removed for ${removeTarget.email}.`;
      members = members.filter((item) => item.user_id !== removeTarget?.user_id);
      removeTarget = null;
    } catch (value) {
      removeError = message(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { removePending = false; }
  }
</script>

<section class="workspace-members" aria-labelledby="workspace-members-title">
  <div class="members-heading">
    <div><p class="eyebrow">Workspace access</p><h2 id="workspace-members-title">Members</h2><p>Manage who can use this workspace and what they can change.</p></div>
    <button class="icon-button" type="button" aria-label="Close workspace members" onclick={onClose}><Icon name="x" size="sm" /></button>
  </div>

  {#if error}<p class="members-feedback error-text" role="alert">{error}</p>{/if}
  {#if success}<p class="members-feedback success-text" role="status">{success}</p>{/if}

  <form class="member-add" onsubmit={add}>
    <div class="member-email"><label for="member-email">Existing account email</label><input id="member-email" class="text-input" type="email" autocomplete="email" bind:value={email} required maxlength="254" /></div>
    <div class="member-role"><label for="member-role">Workspace role</label><div class="select-control-wrap"><select id="member-role" class="text-input select-control" bind:value={role}><option value="editor">Editor</option><option value="viewer">Viewer</option><option value="owner">Owner</option></select><Icon className="select-indicator" name="chevron-down" size="sm" /></div></div>
    <button class="button primary" type="submit" disabled={saving}>{saving ? 'Saving…' : 'Add member'}</button>
  </form>

  {#if loading}
    <p class="members-loading" role="status">Loading members…</p>
  {:else if members.length === 0}
    <p class="members-empty">No workspace members are available.</p>
  {:else}
    <div class="members-list" aria-label="Workspace members">
      {#each members as member (member.user_id)}
        <div class="member-row">
          <div class="member-identity"><strong>{member.email}</strong><code title={member.user_id}>{member.user_id}</code></div>
          <label class="sr-only" for={'role-' + member.user_id}>Role for {member.email}</label>
          <div class="select-control-wrap member-role-choice"><select id={'role-' + member.user_id} class="text-input select-control" value={member.role} disabled={savingID === member.user_id || savingID !== ''} onchange={(event) => void changeRole(member, (event.currentTarget as HTMLSelectElement).value)}><option value="owner">Owner</option><option value="editor">Editor</option><option value="viewer">Viewer</option></select><Icon className="select-indicator" name="chevron-down" size="sm" /></div>
          <button class="button quiet compact" type="button" onclick={() => { removeTarget = member; removeError = ''; }} disabled={savingID !== ''}>Remove</button>
        </div>
      {/each}
    </div>
  {/if}
</section>

<ConfirmDialog
  open={removeTarget !== null}
  title="Remove workspace access?"
  description="This account will no longer be able to view or change resources in this workspace. Its execution history remains available to other workspace members."
  resource={removeTarget?.email ?? ''}
  consequence="A workspace must retain at least one owner."
  confirmLabel="Remove access"
  destructive={true}
  pending={removePending}
  error={removeError}
  oncancel={() => { if (!removePending) removeTarget = null; }}
  onconfirm={() => void remove()}
/>

<style>
  .sr-only { position: absolute; width: 1px; height: 1px; overflow: hidden; clip: rect(0, 0, 0, 0); clip-path: inset(50%); white-space: nowrap; }
  .workspace-members { display: grid; gap: 16px; margin: 0 0 20px; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface-raised); padding: 20px; }
  .members-heading { display: flex; justify-content: space-between; align-items: flex-start; gap: 16px; }
  .members-heading h2 { margin: 3px 0 0; font-size: 18px; line-height: 1.3; }
  .members-heading p:last-child { margin: 6px 0 0; color: var(--muted); font-size: 13px; }
  .member-add { display: grid; grid-template-columns: minmax(200px, 1fr) minmax(140px, 200px) auto; align-items: end; gap: 10px; }
  .member-add label { display: block; margin-bottom: 6px; color: var(--muted); font-size: 12px; }
  .member-add .button { min-height: 40px; }
  .members-feedback, .members-loading, .members-empty { margin: 0; color: var(--muted); font-size: 13px; }
  .members-feedback.error-text { color: var(--danger); }
  .members-feedback.success-text { color: var(--success); }
  .members-list { display: grid; border-top: 1px solid var(--line); }
  .member-row { display: grid; grid-template-columns: minmax(0, 1fr) 150px auto; align-items: center; gap: 12px; min-width: 0; padding: 11px 0; border-bottom: 1px solid var(--line); }
  .member-identity { display: grid; gap: 4px; min-width: 0; }
  .member-identity strong { overflow-wrap: anywhere; font-size: 13px; font-weight: 550; }
  .member-identity code { overflow: hidden; color: var(--muted); font-family: var(--code); font-size: 10px; text-overflow: ellipsis; white-space: nowrap; }
  .member-role-choice { min-width: 0; }
  .member-role-choice .text-input { min-width: 0; }
  @media (max-width: 720px) {
    .workspace-members { padding: 16px; }
    .member-add { grid-template-columns: minmax(0, 1fr) minmax(120px, 160px); }
    .member-add .button { grid-column: 1 / -1; justify-self: start; }
    .member-row { grid-template-columns: minmax(0, 1fr) auto; gap: 8px; }
    .member-identity { grid-column: 1 / -1; }
  }
  @media (max-width: 420px) {
    .member-add { grid-template-columns: minmax(0, 1fr); }
    .member-add .button { width: auto; }
  }
</style>
