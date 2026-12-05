<script lang="ts">
  import { onMount } from 'svelte';
  import { ApiError, type IntervalisApi, type RuntimeProfileRecord } from './lib/api';
  import { timeLabel } from './lib/format';
  import Icon from './lib/Icon.svelte';

  export let api: IntervalisApi;
  export let onConnect: () => void;
  export let allowedImages: string[] = [];

  let items: RuntimeProfileRecord[] = [];
  let name = '';
  let runtime: 'python' | 'node' = 'python';
  let image = '';
  let loading = true;
  let saving = false;
  let error = '';
  let success = '';
  let versionRuntime: Record<string, 'python' | 'node'> = {};
  let versionImage: Record<string, string> = {};
  let renameDraft: Record<string, string> = {};

  $: if (allowedImages.length && !allowedImages.includes(image)) image = allowedImages[0];

  onMount(() => { void load(); });

  function message(value: unknown) { return value instanceof Error ? value.message : 'Runtime profiles could not be loaded.'; }

  async function load() {
    loading = true;
    error = '';
    try {
      items = await api.listRuntimeProfiles();
      versionRuntime = Object.fromEntries(items.map((profile) => [profile.id, profile.current_version.runtime]));
      versionImage = Object.fromEntries(items.map((profile) => [profile.id, profile.current_version.image]));
      renameDraft = Object.fromEntries(items.map((profile) => [profile.id, profile.name]));
    }
    catch (value) { error = message(value); if (value instanceof ApiError && value.status === 401) onConnect(); }
    finally { loading = false; }
  }

  async function create(event: SubmitEvent) {
    event.preventDefault(); saving = true; error = ''; success = '';
    try {
      const created = await api.createRuntimeProfile({ name: name.trim(), runtime, image });
      items = [...items, created].sort((a, b) => a.name.localeCompare(b.name));
      name = '';
      success = `Runtime profile ${created.name} created at version ${created.current_version.version}.`;
    } catch (value) { error = message(value); if (value instanceof ApiError && value.status === 401) onConnect(); }
    finally { saving = false; }
  }

  async function addVersion(profile: RuntimeProfileRecord) {
    saving = true; error = ''; success = '';
    try {
      await api.createRuntimeProfileVersion(profile.id, { runtime: versionRuntime[profile.id] ?? profile.current_version.runtime, image: versionImage[profile.id] ?? profile.current_version.image });
      await load(); success = `A new immutable version was added to ${profile.name}.`;
    } catch (value) { error = message(value); if (value instanceof ApiError && value.status === 401) onConnect(); }
    finally { saving = false; }
  }

  async function rename(profile: RuntimeProfileRecord) {
    const nextName = renameDraft[profile.id]?.trim();
    if (!nextName || nextName === profile.name) return;
    saving = true; error = ''; success = '';
    try {
      const updated = await api.updateRuntimeProfile(profile.id, { name: nextName });
      items = items.map((item) => item.id === updated.id ? updated : item);
      success = `Runtime profile renamed to ${updated.name}.`;
    } catch (value) { error = message(value); if (value instanceof ApiError && value.status === 401) onConnect(); }
    finally { saving = false; }
  }

  async function toggle(profile: RuntimeProfileRecord) {
    saving = true; error = ''; success = '';
    try {
      const updated = await api.updateRuntimeProfile(profile.id, { active: !profile.active });
      items = items.map((item) => item.id === updated.id ? updated : item);
      success = `${profile.name} ${updated.active ? 'enabled' : 'deactivated'}. Published script versions stay pinned.`;
    } catch (value) { error = message(value); if (value instanceof ApiError && value.status === 401) onConnect(); }
    finally { saving = false; }
  }
</script>

<svelte:head><title>Runtime profiles · Intervalis</title></svelte:head>

<div class="page-heading">
  <div><p class="eyebrow">Instance administration</p><h1>Runtime profiles</h1><p class="page-description">Manage approved, digest-pinned execution environments for new script versions.</p></div>
  <button class="button quiet" type="button" onclick={() => void load()} disabled={loading}>Refresh</button>
</div>

{#if error}<div class="profile-feedback error" role="alert"><Icon name="alert-triangle" size="sm" />{error}</div>{/if}
{#if success}<div class="profile-feedback success" role="status">{success}</div>{/if}

<section class="profile-panel" aria-labelledby="new-profile-title">
  <div class="panel-heading"><div><p class="eyebrow">Approved environments</p><h2 id="new-profile-title">Create a runtime profile</h2></div></div>
  <p class="profile-note">Only images already configured in Core’s administrator allowlist can be selected. A profile version is immutable and scripts pin to its exact version.</p>
  {#if !allowedImages.length}<p class="profile-feedback error" role="status">No allowlisted images are available. Configure digest-pinned images in Core before creating runtime profiles.</p>{/if}
  <form class="profile-create-form" onsubmit={create}>
    <label class="profile-field" for="profile-name"><span>Name</span><input class="text-input" id="profile-name" bind:value={name} maxlength="120" required /></label>
    <label class="profile-field" for="profile-runtime"><span>Language</span><select class="text-input" id="profile-runtime" bind:value={runtime}><option value="python">Python</option><option value="node">Node.js</option></select></label>
    <label class="profile-field" for="profile-image"><span>Allowlisted OCI image</span><select class="text-input mono" id="profile-image" bind:value={image} disabled={!allowedImages.length} required>{#each allowedImages as allowed (allowed)}<option value={allowed}>{allowed}</option>{/each}</select></label>
    <div class="profile-create-actions"><button class="button primary" type="submit" disabled={saving || !allowedImages.length}>{saving ? 'Creating…' : 'Create profile'}</button></div>
  </form>
</section>

<section class="profile-panel" aria-labelledby="profiles-title">
  <div class="panel-heading"><div><p class="eyebrow">Versioned catalog</p><h2 id="profiles-title">Runtime profiles</h2></div><span class="profile-count">{items.length}</span></div>
  {#if loading}<div class="loading-state" role="status"><span class="spinner" aria-hidden="true"></span><span>Loading runtime profiles</span></div>
  {:else if !items.length}<div class="profile-empty"><h3>No runtime profiles</h3><p>Create a profile from an allowlisted digest-pinned image. Existing scripts continue to use their published runtime version.</p></div>
  {:else}<div class="profile-list">
    {#each items as profile (profile.id)}
      <article class="profile-row">
        <div class="profile-identity"><div><h3>{profile.name}</h3><span class="profile-version">Version {profile.current_version.version} · {profile.current_version.runtime}</span></div><span class="profile-state" class:active={profile.active}>{profile.active ? 'Active' : 'Inactive'}</span></div>
        <p class="profile-image mono">{profile.current_version.image}</p>
        <div class="profile-meta"><span>Updated {timeLabel(profile.updated_at)}</span><span>{profile.versions.length} immutable {profile.versions.length === 1 ? 'version' : 'versions'}</span></div>
        <details class="profile-history"><summary>Version history</summary><ol>{#each profile.versions as version (version.id)}<li><strong>v{version.version}</strong><span>{version.runtime}</span><code>{version.image}</code><time>{timeLabel(version.created_at)}</time></li>{/each}</ol></details>
        <div class="profile-editors">
          <label for={'profile-rename-' + profile.id}>Profile name<input class="text-input" id={'profile-rename-' + profile.id} value={renameDraft[profile.id] ?? profile.name} oninput={(event) => renameDraft = { ...renameDraft, [profile.id]: event.currentTarget.value }} maxlength="120" /></label>
          <button class="button quiet compact" type="button" onclick={() => void rename(profile)} disabled={saving || !renameDraft[profile.id]?.trim() || renameDraft[profile.id]?.trim() === profile.name}>Rename</button>
        </div>
        <div class="profile-editors version-editor">
          <label for={'profile-version-runtime-' + profile.id}>New version language<select class="text-input" id={'profile-version-runtime-' + profile.id} value={versionRuntime[profile.id] ?? profile.current_version.runtime} onchange={(event) => versionRuntime = { ...versionRuntime, [profile.id]: event.currentTarget.value as 'python' | 'node' }}><option value="python">Python</option><option value="node">Node.js</option></select></label>
          <label for={'profile-version-image-' + profile.id}>Approved image<select class="text-input mono" id={'profile-version-image-' + profile.id} value={versionImage[profile.id] ?? profile.current_version.image} onchange={(event) => versionImage = { ...versionImage, [profile.id]: event.currentTarget.value }}>{#each allowedImages as allowed (allowed)}<option value={allowed}>{allowed}</option>{/each}</select></label>
          <button class="button quiet compact" type="button" onclick={() => void addVersion(profile)} disabled={saving || !allowedImages.includes(versionImage[profile.id] ?? profile.current_version.image)}>Add version</button>
          <button class="button quiet compact" type="button" onclick={() => void toggle(profile)} disabled={saving}>{profile.active ? 'Deactivate' : 'Activate'}</button>
        </div>
      </article>
    {/each}
  </div>{/if}
</section>

<style>
  .profile-panel { min-width: 0; margin: 0 0 18px; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 17px; }
  .panel-heading { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
  .panel-heading h2 { margin: 3px 0 0; font-size: 15px; line-height: 1.35; }
  .profile-note { margin: 13px 0; border-left: 2px solid var(--accent); padding: 5px 10px; color: var(--muted); font-size: 12px; line-height: 1.5; }
  .profile-create-form { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 13px; }
  .profile-field { display: grid; align-content: start; gap: 6px; min-width: 0; font-size: 12px; font-weight: 550; }
  .profile-field input, .profile-field select { width: 100%; min-width: 0; }
  .profile-create-actions { grid-column: 1 / -1; display: flex; justify-content: end; border-top: 1px solid var(--line); padding-top: 12px; }
  .profile-count { color: var(--muted); font-size: 12px; }
  .profile-list { display: grid; margin-top: 12px; }
  .profile-row { min-width: 0; border-top: 1px solid var(--line); padding: 15px 0; }
  .profile-identity { display: flex; align-items: start; justify-content: space-between; gap: 10px; }
  .profile-identity h3 { margin: 0; font-size: 14px; }
  .profile-version, .profile-meta { color: var(--muted); font-size: 11px; }
  .profile-state { border: 1px solid var(--line); border-radius: 999px; padding: 4px 8px; font-size: 10px; }
  .profile-state.active { color: var(--success); }
  .profile-image { margin: 10px 0; font-size: 11px; overflow-wrap: anywhere; }
  .profile-meta { display: flex; flex-wrap: wrap; gap: 14px; }
  .profile-history { margin-top: 10px; color: var(--muted); font-size: 11px; }
  .profile-history summary { cursor: pointer; width: fit-content; }
  .profile-history ol { display: grid; gap: 7px; padding-left: 20px; }
  .profile-history li { display: grid; grid-template-columns: auto auto minmax(0, 1fr) auto; gap: 10px; align-items: start; }
  .profile-history code { min-width: 0; overflow-wrap: anywhere; }
  .profile-editors { display: grid; grid-template-columns: minmax(0, 1fr) auto; align-items: end; gap: 8px; margin-top: 12px; }
  .profile-editors label { display: grid; min-width: 0; gap: 5px; color: var(--muted); font-size: 10px; }
  .profile-editors input, .profile-editors select { width: 100%; min-width: 0; }
  .version-editor { grid-template-columns: minmax(0, 1fr) minmax(0, 1.5fr) auto auto; }
  .profile-empty { padding: 20px 0 8px; color: var(--muted); }
  .profile-empty h3 { color: var(--text); font-size: 13px; }
  .profile-feedback { display: flex; gap: 8px; align-items: center; margin: 0 0 12px; border: 1px solid var(--line); border-radius: var(--control-radius); padding: 10px 12px; font-size: 12px; overflow-wrap: anywhere; }
  .profile-feedback.error { color: var(--danger); }
  .profile-feedback.success { color: var(--success); }
  @media (max-width: 800px) { .profile-create-form { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
  @media (max-width: 800px) { .version-editor { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
  @media (max-width: 560px) { .profile-create-form { grid-template-columns: 1fr; } .profile-create-actions { justify-content: stretch; } .profile-create-actions .button { width: 100%; min-height: 42px; } .profile-history li { grid-template-columns: auto auto minmax(0, 1fr); } .profile-history time { grid-column: 3; } .profile-editors, .version-editor { grid-template-columns: 1fr 1fr; } .profile-editors label { grid-column: 1 / -1; } .profile-editors .button { min-height: 40px; } }
</style>
