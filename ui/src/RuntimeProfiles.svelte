<script lang="ts">
  import { onMount } from 'svelte';
  import { ApiError, type IntervalisApi, type RuntimeProfileRecord } from './lib/api';
  import { timeLabel } from './lib/format';
  import Icon from './lib/Icon.svelte';

  export let api: IntervalisApi;
  export let onConnect: () => void;

  let items: RuntimeProfileRecord[] = [];
  let trustedRegistries: string[] = [];
  let name = '';
  let runtime = 'python';
  let image = '';
  let sourceFilename = 'task.py';
  let executable = 'python';
  let argumentsJSON = '[]';
  let loading = true;
  let saving = false;
  let error = '';
  let success = '';
  let versionRuntime: Record<string, string> = {};
  let versionImage: Record<string, string> = {};
  let versionSourceFilename: Record<string, string> = {};
  let versionExecutable: Record<string, string> = {};
  let versionArguments: Record<string, string> = {};
  let renameDraft: Record<string, string> = {};

  onMount(() => { void load(); });

  function message(value: unknown) { return value instanceof Error ? value.message : 'Runtime profiles could not be loaded.'; }

  function parseArguments(value: string): string[] {
    const parsed: unknown = JSON.parse(value);
    if (!Array.isArray(parsed) || parsed.some((argument) => typeof argument !== 'string')) throw new Error('Arguments must be a JSON array of strings.');
    return parsed;
  }

  async function load() {
    loading = true;
    error = '';
    try {
      [items, trustedRegistries] = await Promise.all([api.listRuntimeProfiles(), api.listRuntimeRegistries()]);
      versionRuntime = Object.fromEntries(items.map((profile) => [profile.id, profile.current_version.runtime]));
      versionImage = Object.fromEntries(items.map((profile) => [profile.id, profile.current_version.image]));
      versionSourceFilename = Object.fromEntries(items.map((profile) => [profile.id, profile.current_version.source_filename]));
      versionExecutable = Object.fromEntries(items.map((profile) => [profile.id, profile.current_version.executable]));
      versionArguments = Object.fromEntries(items.map((profile) => [profile.id, JSON.stringify(profile.current_version.arguments, null, 2)]));
      renameDraft = Object.fromEntries(items.map((profile) => [profile.id, profile.name]));
    }
    catch (value) { error = message(value); if (value instanceof ApiError && value.status === 401) onConnect(); }
    finally { loading = false; }
  }

  async function create(event: SubmitEvent) {
    event.preventDefault(); saving = true; error = ''; success = '';
    try {
      const created = await api.createRuntimeProfile({ name: name.trim(), runtime, image, source_filename: sourceFilename, executable, arguments: parseArguments(argumentsJSON) });
      items = [...items, created].sort((a, b) => a.name.localeCompare(b.name));
      name = '';
      success = `Runtime profile ${created.name} published at version ${created.current_version.version}.`;
    } catch (value) { error = message(value); if (value instanceof ApiError && value.status === 401) onConnect(); }
    finally { saving = false; }
  }

  async function addVersion(profile: RuntimeProfileRecord) {
    saving = true; error = ''; success = '';
    try {
      await api.createRuntimeProfileVersion(profile.id, {
        runtime: versionRuntime[profile.id] ?? profile.current_version.runtime,
        image: versionImage[profile.id] ?? profile.current_version.image,
        source_filename: versionSourceFilename[profile.id] ?? profile.current_version.source_filename,
        executable: versionExecutable[profile.id] ?? profile.current_version.executable,
        arguments: parseArguments(versionArguments[profile.id] ?? '[]')
      });
      await load(); success = `A new immutable version was published for ${profile.name}.`;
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

<details class="profile-panel profile-create">
  <summary class="panel-heading"><div><p class="eyebrow">Approved environments</p><h2 id="new-profile-title">Publish a runtime</h2></div></summary>
      <p class="profile-note">New versions use digest-pinned images from the trusted registries configured for this deployment.</p>
  {#if !trustedRegistries.length}<p class="profile-feedback error" role="status">No trusted registries are configured for runtime profiles.</p>{:else}<p class="profile-registries">Trusted registries: <span class="mono">{trustedRegistries.join(', ')}</span></p>{/if}
  <form class="profile-create-form" onsubmit={create}>
    <label class="profile-field" for="profile-name"><span>Name</span><input class="text-input" id="profile-name" bind:value={name} maxlength="120" required /></label>
    <label class="profile-field" for="profile-runtime"><span>Runtime key</span><input class="text-input" id="profile-runtime" bind:value={runtime} pattern="[a-z][a-z0-9_\-]*" maxlength="40" required /></label>
    <label class="profile-field" for="profile-image"><span>OCI image digest</span><input class="text-input mono" id="profile-image" bind:value={image} placeholder="docker.io/library/python:3.12-alpine@sha256:…" maxlength="512" required disabled={!trustedRegistries.length} /></label>
    <label class="profile-field" for="profile-source"><span>Source filename</span><input class="text-input mono" id="profile-source" bind:value={sourceFilename} maxlength="128" required /></label>
    <label class="profile-field" for="profile-executable"><span>Executable</span><input class="text-input mono" id="profile-executable" bind:value={executable} maxlength="256" required /></label>
    <label class="profile-field" for="profile-arguments"><span>Arguments (JSON string array)</span><textarea class="text-input mono" id="profile-arguments" bind:value={argumentsJSON} rows="3" spellcheck="false"></textarea></label>
    <div class="profile-create-actions"><button class="button primary" type="submit" disabled={saving || !trustedRegistries.length}>{saving ? 'Publishing…' : 'Publish runtime'}</button></div>
  </form>
</details>

<section class="profile-panel" aria-labelledby="profiles-title">
  <div class="panel-heading"><div><p class="eyebrow">Versioned catalog</p><h2 id="profiles-title">Runtime profiles</h2></div><span class="profile-count">{items.length}</span></div>
  {#if loading}<div class="loading-state" role="status"><span class="spinner" aria-hidden="true"></span><span>Loading runtime profiles</span></div>
  {:else if !items.length}<div class="profile-empty"><h3>No runtime profiles</h3><p>Published scripts keep their pinned runtime version.</p></div>
  {:else}<div class="profile-list">
    {#each items as profile (profile.id)}
      <article class="profile-row">
        <div class="profile-identity"><div><h3>{profile.name}</h3><span class="profile-version">Version {profile.current_version.version} · {profile.current_version.runtime}</span></div><span class="profile-state" class:active={profile.active}>{profile.active ? 'Active' : 'Inactive'}</span></div>
        <p class="profile-image mono">{profile.current_version.image}</p>
        <div class="profile-meta"><span>Updated {timeLabel(profile.updated_at)}</span><span>{profile.versions.length} immutable {profile.versions.length === 1 ? 'version' : 'versions'}</span></div>
        <details class="profile-history"><summary>Version history</summary><ol>{#each profile.versions as version (version.id)}<li><strong>v{version.version}</strong><span>{version.runtime} · {version.executable}</span><code>{version.image}</code><time>{timeLabel(version.created_at)}</time></li>{/each}</ol></details>
        <details class="profile-editor">
          <summary>Edit profile</summary>
          <div class="profile-editors">
          <label for={'profile-rename-' + profile.id}>Profile name<input class="text-input" id={'profile-rename-' + profile.id} value={renameDraft[profile.id] ?? profile.name} oninput={(event) => renameDraft = { ...renameDraft, [profile.id]: event.currentTarget.value }} maxlength="120" /></label>
          <button class="button quiet compact" type="button" onclick={() => void rename(profile)} disabled={saving || !renameDraft[profile.id]?.trim() || renameDraft[profile.id]?.trim() === profile.name}>Rename</button>
          </div>
          <div class="profile-editors version-editor">
          <label for={'profile-version-runtime-' + profile.id}>Runtime key<input class="text-input" id={'profile-version-runtime-' + profile.id} value={versionRuntime[profile.id] ?? profile.current_version.runtime} oninput={(event) => versionRuntime = { ...versionRuntime, [profile.id]: event.currentTarget.value }} maxlength="40" /></label>
          <label for={'profile-version-image-' + profile.id}>OCI image digest<input class="text-input mono" id={'profile-version-image-' + profile.id} value={versionImage[profile.id] ?? profile.current_version.image} oninput={(event) => versionImage = { ...versionImage, [profile.id]: event.currentTarget.value }} maxlength="512" /></label>
          <label for={'profile-version-source-' + profile.id}>Source filename<input class="text-input mono" id={'profile-version-source-' + profile.id} value={versionSourceFilename[profile.id] ?? profile.current_version.source_filename} oninput={(event) => versionSourceFilename = { ...versionSourceFilename, [profile.id]: event.currentTarget.value }} maxlength="128" /></label>
          <label for={'profile-version-executable-' + profile.id}>Executable<input class="text-input mono" id={'profile-version-executable-' + profile.id} value={versionExecutable[profile.id] ?? profile.current_version.executable} oninput={(event) => versionExecutable = { ...versionExecutable, [profile.id]: event.currentTarget.value }} maxlength="256" /></label>
          <label for={'profile-version-arguments-' + profile.id}>Arguments<textarea class="text-input mono" id={'profile-version-arguments-' + profile.id} value={versionArguments[profile.id] ?? '[]'} oninput={(event) => versionArguments = { ...versionArguments, [profile.id]: event.currentTarget.value }} rows="2" spellcheck="false"></textarea></label>
          <button class="button quiet compact" type="button" onclick={() => void addVersion(profile)} disabled={saving || !versionImage[profile.id]?.trim()} >Publish version</button>
          <button class="button quiet compact" type="button" onclick={() => void toggle(profile)} disabled={saving}>{profile.active ? 'Deactivate' : 'Activate'}</button>
          </div>
        </details>
      </article>
    {/each}
  </div>{/if}
</section>

<style>
  .profile-panel { min-width: 0; margin: 0 0 18px; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 17px; }
  .panel-heading { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
  .panel-heading h2 { margin: 3px 0 0; font-size: 15px; line-height: 1.35; }
  .profile-note { margin: 13px 0; border-left: 2px solid var(--accent); padding: 5px 10px; color: var(--muted); font-size: 12px; line-height: 1.5; }
  .profile-registries { margin: -5px 0 13px; color: var(--muted); font-size: 11px; overflow-wrap: anywhere; }
  .profile-create-form { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 13px; }
  .profile-field { display: grid; align-content: start; gap: 6px; min-width: 0; font-size: 12px; font-weight: 550; }
  .profile-field input { width: 100%; min-width: 0; }
  .profile-field textarea, .profile-editors textarea { width: 100%; min-width: 0; resize: vertical; font-size: 11px; }
  .profile-create-actions { grid-column: 1 / -1; display: flex; justify-content: end; border-top: 1px solid var(--line); padding-top: 12px; }
  .profile-count { color: var(--muted); font-size: 12px; }
  .profile-list { display: grid; margin-top: 12px; }
  .profile-row { display: grid; grid-template-columns: minmax(150px, 1fr) minmax(260px, 2fr) minmax(145px, 1fr) auto; align-items: center; gap: 12px; min-width: 0; border-top: 1px solid var(--line); padding: 10px 0; }
  .profile-identity { display: flex; align-items: start; justify-content: space-between; gap: 8px; min-width: 0; }
  .profile-identity h3 { margin: 0; font-size: 14px; }
  .profile-version, .profile-meta { color: var(--muted); font-size: 11px; }
  .profile-state { border: 1px solid var(--line); border-radius: 999px; padding: 4px 8px; font-size: 10px; }
  .profile-state.active { color: var(--success); }
  .profile-image { margin: 0; font-size: 11px; overflow-wrap: anywhere; }
  .profile-meta { display: grid; gap: 4px; color: var(--muted); font-size: 11px; }
  .profile-history, .profile-editor { grid-column: 1 / -1; }
  .profile-history { color: var(--muted); font-size: 11px; }
  .profile-history summary { cursor: pointer; width: fit-content; }
  .profile-history ol { display: grid; gap: 7px; padding-left: 20px; }
  .profile-history li { display: grid; grid-template-columns: auto auto minmax(0, 1fr) auto; gap: 10px; align-items: start; }
  .profile-history code { min-width: 0; overflow-wrap: anywhere; }
  .profile-editor { border-top: 1px solid var(--line); padding-top: 9px; color: var(--muted); font-size: 11px; }
  .profile-editor > summary { cursor: pointer; width: fit-content; }
  .profile-create > summary { cursor: pointer; list-style: none; }
  .profile-create > summary::-webkit-details-marker { display: none; }
  .profile-create > summary::after { content: '+'; color: var(--accent); font-size: 16px; }
  .profile-create[open] > summary::after { content: '−'; }
  .profile-editors { display: grid; grid-template-columns: minmax(0, 1fr) auto; align-items: end; gap: 8px; margin-top: 12px; }
  .profile-editors label { display: grid; min-width: 0; gap: 5px; color: var(--muted); font-size: 10px; }
  .profile-editors input { width: 100%; min-width: 0; }
  .version-editor { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .version-editor button { justify-self: start; }
  .profile-empty { padding: 20px 0 8px; color: var(--muted); }
  .profile-empty h3 { color: var(--text); font-size: 13px; }
  .profile-feedback { display: flex; gap: 8px; align-items: center; margin: 0 0 12px; border: 1px solid var(--line); border-radius: var(--control-radius); padding: 10px 12px; font-size: 12px; overflow-wrap: anywhere; }
  .profile-feedback.error { color: var(--danger); }
  .profile-feedback.success { color: var(--success); }
  @media (max-width: 800px) { .profile-create-form { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
  @media (max-width: 800px) { .version-editor { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
  @media (max-width: 800px) { .profile-row { grid-template-columns: minmax(0, 1fr) minmax(0, 1fr); } .profile-identity, .profile-image { grid-column: 1 / -1; } .profile-meta { grid-column: 1; } }
  @media (max-width: 560px) { .profile-create-form { grid-template-columns: 1fr; } .profile-create-actions { justify-content: stretch; } .profile-create-actions .button { width: 100%; min-height: 42px; } .profile-row { grid-template-columns: 1fr; } .profile-identity, .profile-image, .profile-meta, .profile-history, .profile-editor { grid-column: 1; } .profile-history li { grid-template-columns: auto auto minmax(0, 1fr); } .profile-history time { grid-column: 3; } .profile-editors, .version-editor { grid-template-columns: 1fr 1fr; } .profile-editors label { grid-column: 1 / -1; } .profile-editors .button { min-height: 40px; } }
</style>
