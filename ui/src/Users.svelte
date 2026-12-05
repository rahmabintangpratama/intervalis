<script lang="ts">
  import { onMount } from 'svelte';
  import ConfirmDialog from './ConfirmDialog.svelte';
  import IdentifierValue from './IdentifierValue.svelte';
  import Icon from './lib/Icon.svelte';
  import VisibilityInput from './VisibilityInput.svelte';
  import { ApiError, type AuditEvent, type IntervalisApi, type ManagedUser, type SessionUser } from './lib/api';
  import { timeLabel } from './lib/format';

  export let api: IntervalisApi;
  export let identity: SessionUser;
  export let onConnect: () => void;

  let users: ManagedUser[] = [];
  let events: AuditEvent[] = [];
  let roleEdits: Record<string, string> = {};
  let passwordEdits: Record<string, string> = {};
  let email = '';
  let password = '';
  let role = 'operator';
  let loading = true;
  let saving = false;
  let savingUser = '';
  let error = '';
  let success = '';
  let confirmation: ManagedUser | null = null;
  let confirmationPending = false;
  let confirmationError = '';

  onMount(() => { void load(); });

  async function load() {
    loading = true;
    error = '';
    try {
      [users, events] = await Promise.all([api.listUsers(), api.listAuditEvents()]);
      roleEdits = Object.fromEntries(users.map((user) => [user.id, user.role]));
    } catch (value) {
      error = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { loading = false; }
  }

  function errorText(value: unknown) { return value instanceof Error ? value.message : 'An unexpected error occurred.'; }

  async function create(event: SubmitEvent) {
    event.preventDefault();
    saving = true;
    error = '';
    success = '';
    try {
      const user = await api.createUser({ email, password, role });
      users = [user, ...users].sort((a, b) => a.email.localeCompare(b.email));
      roleEdits = { ...roleEdits, [user.id]: user.role };
      passwordEdits = { ...passwordEdits, [user.id]: '' };
      password = '';
      email = '';
      success = `Account created for ${user.email}. Share the initial password through a secure channel.`;
      await refreshAudit();
    } catch (value) {
      error = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { saving = false; }
  }

  async function save(user: ManagedUser) {
    savingUser = user.id;
    error = '';
    success = '';
    const nextRole = roleEdits[user.id] ?? user.role;
    const nextPassword = passwordEdits[user.id] ?? '';
    try {
      const updated = await api.updateUser(user.id, {
        ...(nextRole !== user.role ? { role: nextRole } : {}),
        ...(nextPassword ? { password: nextPassword } : {})
      });
      users = users.map((item) => item.id === updated.id ? updated : item);
      passwordEdits = { ...passwordEdits, [user.id]: '' };
      roleEdits = { ...roleEdits, [user.id]: updated.role };
      success = nextPassword ? `Account updated. Existing sessions for ${updated.email} were revoked.` : `Account updated for ${updated.email}.`;
      await refreshAudit();
    } catch (value) {
      error = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { savingUser = ''; }
  }

  async function toggleActive(user: ManagedUser) {
    confirmationPending = true;
    confirmationError = '';
    try {
      const updated = await api.updateUser(user.id, { is_active: !user.is_active });
      users = users.map((item) => item.id === updated.id ? updated : item);
      success = updated.is_active ? `Account reactivated for ${updated.email}.` : `Account deactivated for ${updated.email}; active sessions were revoked.`;
      confirmation = null;
      await refreshAudit();
    } catch (value) {
      confirmationError = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { confirmationPending = false; }
  }

  async function refreshAudit() {
    try { events = await api.listAuditEvents(); }
    catch (value) { error = errorText(value); }
  }
</script>

<svelte:head><title>Users and access · Intervalis</title></svelte:head>

<div class="page-heading">
  <div><p class="eyebrow">Instance administration</p><h1>Users and access</h1><p class="page-description">Manage who can view or operate this shared Intervalis instance.</p></div>
  <button class="button quiet" onclick={load} disabled={loading}>Refresh</button>
</div>

{#if error}<div class="user-feedback error" role="alert"><Icon name="alert-triangle" size="sm" />{error}</div>{/if}
{#if success}<div class="user-feedback success" role="status">{success}</div>{/if}

<section class="user-panel" aria-labelledby="create-user-title">
  <div class="user-panel-heading"><div><p class="eyebrow">Account provisioning</p><h2 id="create-user-title">Add a user</h2></div></div>
  <p class="user-note">Instance roles control account administration. Workspace membership separately controls access to scripts, workflows, schedules, and runs.</p>
  <form class="user-create-form" onsubmit={create}>
    <div class="field"><label for="new-user-email">Email</label><input class="text-input" id="new-user-email" type="email" bind:value={email} autocomplete="off" maxlength="320" required /></div>
    <div class="field"><label for="new-user-password">Initial password</label><VisibilityInput id="new-user-password" ariaLabel="initial password" bind:value={password} autocomplete="new-password" minlength={12} required /><small>At least 12 characters. Share it with the user through a separate secure channel.</small></div>
    <div class="field"><label for="new-user-role">Role</label><select class="text-input" id="new-user-role" bind:value={role}><option value="operator">Operator</option><option value="viewer">Viewer</option><option value="admin">Administrator</option></select></div>
    <button class="button primary" type="submit" disabled={saving}>{saving ? 'Creating…' : 'Create account'}</button>
  </form>
</section>

<section class="user-panel" aria-labelledby="users-title">
  <div class="user-panel-heading"><div><p class="eyebrow">Instance accounts</p><h2 id="users-title">Users <span class="user-count">{users.length}</span></h2></div></div>
  {#if loading}<div class="loading-state" role="status"><span class="spinner" aria-hidden="true"></span><span>Loading users</span></div>
  {:else if users.length === 0}<div class="user-empty">No user accounts are available.</div>
  {:else}
    <div class="user-list">
      {#each users as user (user.id)}
        <article class="user-row">
          <div class="user-identity"><strong>{user.email}</strong><span>{user.is_active ? 'Active' : 'Inactive'} · Added {timeLabel(user.created_at)}</span></div>
          <label class="user-role"><span>Role</span><select class="text-input" aria-label={'Role for ' + user.email} bind:value={roleEdits[user.id]} disabled={!user.is_active}><option value="viewer">Viewer</option><option value="operator">Operator</option><option value="admin">Administrator</option></select></label>
          <label class="user-reset"><span>Reset password</span><VisibilityInput ariaLabel={'new password for ' + user.email} autocomplete="new-password" minlength={12} placeholder="Leave blank to keep" bind:value={passwordEdits[user.id]} disabled={user.id === identity.id || !user.is_active} /></label>
          <div class="user-actions">
            <button class="button compact" onclick={() => save(user)} disabled={savingUser === user.id || !user.is_active || ((roleEdits[user.id] ?? user.role) === user.role && !(passwordEdits[user.id] ?? ''))}>{savingUser === user.id ? 'Saving…' : 'Save'}</button>
            {#if user.id !== identity.id}<button class="button quiet compact" onclick={() => { confirmation = user; confirmationError = ''; }}>{user.is_active ? 'Deactivate' : 'Reactivate'}</button>{/if}
          </div>
        </article>
      {/each}
    </div>
  {/if}
</section>

<section class="user-panel" aria-labelledby="audit-title">
  <div class="user-panel-heading"><div><p class="eyebrow">Security history</p><h2 id="audit-title">Recent audit events</h2></div></div>
  {#if events.length === 0}<div class="user-empty">No audit events recorded.</div>
  {:else}<div class="audit-list">
    {#each events as event (event.id)}
      <div class="audit-row"><span class="audit-action">{event.action.replaceAll('.', ' ')}</span><span>{event.actor_email || 'System'}</span><span>{event.target_type}</span><span class="audit-target"><IdentifierValue value={event.target_id || '—'} label="Audit target ID" /></span><time datetime={event.created_at}>{timeLabel(event.created_at)}</time></div>
    {/each}
  </div>{/if}
</section>

<ConfirmDialog
  open={confirmation !== null}
  title={confirmation?.is_active ? 'Deactivate account?' : 'Reactivate account?'}
  description={confirmation?.is_active ? 'This user will no longer be able to sign in.' : 'This user will be able to sign in again with their existing password.'}
  resource={confirmation?.email ?? ''}
  consequence={confirmation?.is_active ? 'All existing sessions will be revoked. This action does not delete execution history.' : 'The account will regain access according to its assigned role.'}
  confirmLabel={confirmation?.is_active ? 'Deactivate account' : 'Reactivate account'}
  destructive={confirmation?.is_active ?? false}
  pending={confirmationPending}
  error={confirmationError}
  oncancel={() => { if (!confirmationPending) confirmation = null; }}
  onconfirm={() => confirmation && void toggleActive(confirmation)}
/>

<style>
  .user-panel { min-width: 0; margin: 0 0 18px; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 17px; }
  .user-panel-heading { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
  .user-panel-heading h2 { margin: 3px 0 0; font-size: 15px; line-height: 1.35; }
  .user-count { display: inline-block; margin-left: 5px; color: var(--muted); font-size: 12px; font-weight: 450; }
  .user-note { margin: 13px 0; border-left: 2px solid var(--warning); padding: 5px 10px; color: var(--muted); font-size: 12px; line-height: 1.5; }
  .user-create-form { display: grid; grid-template-columns: minmax(150px, 1fr) minmax(210px, 1.3fr) minmax(140px, .7fr) auto; align-items: end; gap: 12px; }
  .user-create-form .field, .user-role, .user-reset { display: grid; min-width: 0; gap: 6px; }
  .user-create-form label, .user-role > span, .user-reset > span { color: var(--muted); font-size: 11px; }
  .user-create-form small { color: var(--muted); font-size: 10px; line-height: 1.4; }
  .user-feedback { display: flex; align-items: flex-start; gap: 8px; margin: 0 0 14px; border: 1px solid var(--line); border-radius: var(--control-radius); padding: 10px 12px; line-height: 1.45; overflow-wrap: anywhere; }
  .user-feedback.error { color: var(--danger); }
  .user-feedback.success { color: var(--success); }
  .user-list { display: grid; margin-top: 13px; }
  .user-row { display: grid; grid-template-columns: minmax(170px, 1.2fr) minmax(130px, .7fr) minmax(170px, 1fr) auto; align-items: end; gap: 12px; border-top: 1px solid var(--line); padding: 12px 0; }
  .user-identity { display: grid; min-width: 0; gap: 5px; align-self: center; }
  .user-identity strong { overflow-wrap: anywhere; font-weight: 550; }
  .user-identity span { color: var(--muted); font-size: 10px; }
  .user-role, .user-reset { align-content: end; }
  .user-actions { display: flex; flex-wrap: wrap; gap: 6px; }
  .user-empty { margin-top: 12px; color: var(--muted); }
  .audit-list { display: grid; margin-top: 12px; }
  .audit-row { display: grid; grid-template-columns: minmax(130px, 1fr) minmax(130px, 1fr) 90px minmax(100px, 1fr) 150px; align-items: center; gap: 12px; min-width: 0; border-top: 1px solid var(--line); padding: 10px 0; color: var(--muted); font-size: 11px; }
  .audit-action { color: var(--ink); text-transform: capitalize; }
  .audit-target { min-width: 0; }
  .audit-row time { text-align: right; white-space: nowrap; }
  @media (max-width: 900px) {
    .user-create-form { grid-template-columns: repeat(2, minmax(0, 1fr)); }
    .user-create-form > button { min-height: 40px; }
    .user-row { grid-template-columns: minmax(0, 1fr) minmax(140px, .8fr); align-items: start; }
    .user-identity { grid-column: 1 / -1; }
    .user-actions { grid-column: 1 / -1; }
    .audit-row { grid-template-columns: minmax(0, 1fr) minmax(0, 1fr); }
    .audit-row time { text-align: left; }
  }
  @media (max-width: 560px) {
    .user-panel { padding: 14px; }
    .user-create-form { grid-template-columns: minmax(0, 1fr); }
    .user-create-form > button { min-height: 44px; }
    .user-row { grid-template-columns: minmax(0, 1fr); gap: 10px; }
    .user-identity, .user-actions { grid-column: auto; }
    .user-actions .button { min-height: 40px; }
    .audit-row { gap: 6px 12px; }
  }
</style>
