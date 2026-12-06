<script lang="ts">
  import { onMount } from 'svelte';
  import { ApiError, type IntervalisApi, type RegisteredRunner, type RunnerRegistry } from './lib/api';
  import { timeLabel } from './lib/format';
  import ConfirmDialog from './ConfirmDialog.svelte';
  import Icon from './lib/Icon.svelte';

  export let api: IntervalisApi;
  export let onConnect: () => void;

  type PendingAction = { kind: 'revoke' | 'rotate'; runner: RegisteredRunner };
  const runnerIDPattern = '[A-Za-z0-9][A-Za-z0-9._-]{0,63}';
  let registry: RunnerRegistry | null = null;
  let runnerID = '';
  let name = '';
  let loading = true;
  let saving = false;
  let error = '';
  let success = '';
  let confirmation: PendingAction | null = null;
  let confirmationPending = false;
  let confirmationError = '';
  let issuedCredential: { runner: RegisteredRunner; token: string; rotated: boolean } | null = null;
  let copied = false;
  let copyError = '';

  onMount(() => { void load(); });

  function errorText(value: unknown) {
    return value instanceof Error ? value.message : 'Runner administration failed.';
  }

  async function load() {
    loading = true;
    error = '';
    try { registry = await api.listRunners(); }
    catch (value) {
      error = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { loading = false; }
  }

  async function create(event: SubmitEvent) {
    event.preventDefault();
    saving = true;
    error = '';
    success = '';
    issuedCredential = null;
    try {
      const created = await api.createRunner({ id: runnerID.trim(), name: name.trim() });
      registry = registry ? { ...registry, items: [...registry.items, created.runner].sort((a, b) => a.name.localeCompare(b.name)) } : registry;
      issuedCredential = { runner: created.runner, token: created.token, rotated: false };
      runnerID = '';
      name = '';
    } catch (value) {
      error = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { saving = false; }
  }

  async function performConfirmedAction() {
    if (!confirmation) return;
    confirmationPending = true;
    confirmationError = '';
    issuedCredential = null;
    try {
      if (confirmation.kind === 'revoke') {
        const updated = await api.revokeRunner(confirmation.runner.id);
        registry = registry ? { ...registry, items: registry.items.map((runner) => runner.id === updated.id ? updated : runner) } : registry;
        success = `Runner ${updated.name} was revoked. Its token can no longer authenticate.`;
      } else {
        const rotated = await api.rotateRunnerToken(confirmation.runner.id);
        registry = registry ? { ...registry, items: registry.items.map((runner) => runner.id === rotated.runner.id ? rotated.runner : runner) } : registry;
        issuedCredential = { runner: rotated.runner, token: rotated.token, rotated: true };
      }
      confirmation = null;
    } catch (value) {
      confirmationError = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { confirmationPending = false; }
  }

  async function copyToken() {
    if (!issuedCredential) return;
    copied = false;
    copyError = '';
    try {
      await navigator.clipboard.writeText(issuedCredential.token);
      copied = true;
    } catch {
      copyError = 'Clipboard access was unavailable. Select and copy the token from the field.';
    }
  }

  function dismissToken() {
    issuedCredential = null;
    copied = false;
    copyError = '';
  }

  function memory(bytes: number) {
    if (!Number.isFinite(bytes) || bytes < 0) return 'Unavailable';
    if (bytes < 1024 ** 3) return `${(bytes / 1024 ** 2).toFixed(0)} MiB`;
    return `${(bytes / 1024 ** 3).toFixed(1)} GiB`;
  }

  function storage(bytes: number) {
    if (!Number.isFinite(bytes) || bytes < 0) return 'Unavailable';
    if (bytes >= 1024 ** 3) return `${(bytes / 1024 ** 3).toFixed(2)} GiB`;
    if (bytes >= 1024 ** 2) return `${(bytes / 1024 ** 2).toFixed(1)} MiB`;
    return `${Math.round(bytes / 1024)} KiB`;
  }
</script>

<svelte:head><title>Runners · Intervalis</title></svelte:head>

<div class="page-heading">
  <div><p class="eyebrow">Instance administration</p><h1>Runners</h1><p class="page-description">Register execution agents and inspect their latest authenticated capacity and storage reports.</p></div>
  <button class="button quiet" type="button" onclick={() => void load()} disabled={loading}>Refresh</button>
</div>

{#if error}<div class="runner-feedback error" role="alert"><Icon name="alert-triangle" size="sm" />{error}</div>{/if}
{#if success}<div class="runner-feedback success" role="status">{success}</div>{/if}

{#if issuedCredential}
  <section class="issued-credential" aria-labelledby="credential-title" role="status">
    <div class="credential-heading"><div><p class="eyebrow">One-time credential</p><h2 id="credential-title">{issuedCredential.rotated ? 'Runner token rotated' : 'Runner registered'}</h2></div><button class="button quiet compact" type="button" onclick={dismissToken}>Dismiss</button></div>
    <p>{issuedCredential.runner.name} ({issuedCredential.runner.id}) — copy this token to the trusted Runner environment now. It will not be shown again.</p>
    {#if issuedCredential.rotated}<p class="credential-warning">The previous token was invalidated immediately. Update the Runner before it can reconnect.</p>{/if}
    <label class="token-field" for="runner-token">Runner token</label>
    <div class="token-row"><input id="runner-token" class="text-input" type="text" readonly value={issuedCredential.token} onclick={(event) => (event.currentTarget as HTMLInputElement).select()} /><button class="button primary" type="button" onclick={() => void copyToken()}>{copied ? 'Copied' : 'Copy token'}</button></div>
    {#if copyError}<p class="runner-feedback error" role="alert">{copyError}</p>{/if}
    <p class="credential-hint">Set <code>RUNNER_ID={issuedCredential.runner.id}</code> and <code>INTERVALIS_RUNNER_TOKEN</code> in the Runner’s protected environment. Do not place the token in workflow definitions or source control.</p>
  </section>
{/if}

<section class="runner-panel" aria-labelledby="register-runner-title">
  <div class="panel-heading"><div><p class="eyebrow">Enrollment</p><h2 id="register-runner-title">Register a Runner</h2></div></div>
  <p class="runner-note">Intervalis returns a new credential once. Use a unique identity for each Runner process and store its token as a deployment secret.</p>
  <form class="runner-create-form" onsubmit={create}>
    <label class="runner-field" for="runner-id"><span>Runner ID</span><small>1–64 letters, digits, dots, underscores, or hyphens.</small><input class="text-input" id="runner-id" bind:value={runnerID} maxlength="64" pattern={runnerIDPattern} autocomplete="off" required /></label>
    <label class="runner-field" for="runner-name"><span>Display name</span><small>Shown to instance administrators.</small><input class="text-input" id="runner-name" bind:value={name} maxlength="120" autocomplete="off" required /></label>
    <div class="runner-create-actions"><button class="button primary" type="submit" disabled={saving}>{saving ? 'Registering…' : 'Register Runner'}</button></div>
  </form>
</section>

<section class="runner-panel" aria-labelledby="registered-runners-title">
  <div class="panel-heading"><div><p class="eyebrow">Enrollment and capacity</p><h2 id="registered-runners-title">Registered Runners {#if registry}<span class="runner-count">{registry.items.length + 1}</span>{/if}</h2></div></div>
  {#if loading}<div class="loading-state" role="status"><span class="spinner" aria-hidden="true"></span><span>Loading Runners</span></div>
  {:else if registry}
    <div class="runner-list">
      <article class="runner-row bootstrap-runner">
        <div class="runner-identity"><strong>{registry.bootstrap_runner_id}</strong><span>Bootstrap Runner · token managed in Core deployment configuration</span></div>
        <span class="runner-state enabled">Configured</span>
      </article>
      {#each registry.items as runner (runner.id)}
        <article class="runner-row">
          <div class="runner-identity"><strong>{runner.name}</strong><span class="runner-id">{runner.id}</span></div>
          <span class="runner-state" class:enabled={runner.enabled} class:disabled={!runner.enabled}>{runner.enabled ? 'Enabled' : 'Revoked'}</span>
          <div class="runner-status">
            {#if runner.resource_status}
              <span>{runner.resource_status.profile} profile · {runner.status_stale ? 'stale report' : runner.resource_status.telemetry}</span>
              <span>Effective capacity: {memory(runner.resource_status.effective_memory_free_bytes)} memory · {runner.resource_status.effective_cpu_cores.toFixed(1)} CPU cores</span>
              <span>Admission: {runner.resource_status.wait_reason || 'no wait reported'}</span>
              <span>Docker data-root: {runner.status_stale ? 'stale' : runner.resource_status.storage_telemetry === 'available' ? storage(runner.resource_status.docker_root_free_bytes) : runner.resource_status.storage_telemetry} · reserve {runner.resource_status.minimum_docker_free_bytes > 0 ? storage(runner.resource_status.minimum_docker_free_bytes) : 'not configured'}</span>
              <span>Capacity report {timeLabel(runner.resource_status.updated_at)}</span>
            {:else}<span>Capacity report unavailable</span>{/if}
            <span>{runner.last_seen_at ? `Last authenticated ${timeLabel(runner.last_seen_at)}` : 'Never connected'}</span>
          </div>
          {#if runner.enabled}
            <div class="runner-actions"><button class="button quiet compact" type="button" onclick={() => { confirmation = { kind: 'rotate', runner }; confirmationError = ''; }}>Rotate token</button><button class="button quiet compact revoke" type="button" onclick={() => { confirmation = { kind: 'revoke', runner }; confirmationError = ''; }}>Revoke</button></div>
          {/if}
        </article>
      {/each}
    </div>
  {/if}
</section>

<ConfirmDialog
  open={confirmation !== null}
  title={confirmation?.kind === 'rotate' ? 'Rotate this Runner token?' : 'Revoke this Runner?'}
  description={confirmation?.kind === 'rotate' ? 'The current token is replaced immediately. The Runner will stop authenticating until its deployment is updated with the new token.' : 'The Runner token will be disabled immediately. Active attempts remain fenced to their original Runner identity and may require operator reconciliation.'}
  resource={confirmation?.runner.name ?? ''}
  consequence={confirmation?.runner.id ?? ''}
  confirmLabel={confirmation?.kind === 'rotate' ? 'Rotate token' : 'Revoke Runner'}
  destructive={confirmation?.kind === 'revoke'}
  pending={confirmationPending}
  error={confirmationError}
  oncancel={() => { if (!confirmationPending) confirmation = null; }}
  onconfirm={() => void performConfirmedAction()}
/>

<style>
  .runner-panel { min-width: 0; margin: 0 0 18px; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 17px; }
  .panel-heading { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
  .panel-heading h2 { margin: 3px 0 0; font-size: 15px; line-height: 1.35; }
  .runner-count { display: inline-block; margin-left: 5px; color: var(--muted); font-size: 12px; font-weight: 450; }
  .runner-note, .credential-hint { margin: 13px 0; border-left: 2px solid var(--warning); padding: 5px 10px; color: var(--muted); font-size: 12px; line-height: 1.5; overflow-wrap: anywhere; }
  .runner-create-form { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 14px; }
  .runner-field { display: grid; align-content: start; gap: 6px; min-width: 0; font-size: 12px; font-weight: 550; }
  .runner-field small { min-height: 15px; color: var(--muted); font-size: 11px; font-weight: 400; }
  .runner-field input { width: 100%; min-width: 0; }
  .runner-create-actions { grid-column: 1 / -1; display: flex; justify-content: end; border-top: 1px solid var(--line); padding-top: 12px; }
  .runner-list { display: grid; gap: 0; margin-top: 12px; }
  .runner-row { display: grid; grid-template-columns: minmax(170px, 1fr) auto minmax(220px, 1.4fr) auto; align-items: center; gap: 12px; border-top: 1px solid var(--line); padding: 13px 0; }
  .runner-identity { display: grid; min-width: 0; gap: 4px; }
  .runner-identity strong { font-size: 12px; font-weight: 600; overflow-wrap: anywhere; }
  .runner-identity > span, .runner-status { color: var(--muted); font-size: 11px; line-height: 1.5; overflow-wrap: anywhere; }
  .runner-id { font-family: var(--code); }
  .runner-state { width: fit-content; border: 1px solid var(--line); border-radius: 999px; padding: 4px 8px; font-size: 10px; white-space: nowrap; }
  .runner-state.enabled { color: var(--success); }
  .runner-state.disabled { color: var(--danger); }
  .runner-status { display: grid; }
  .runner-actions { display: flex; flex-wrap: wrap; justify-content: end; gap: 6px; }
  .runner-actions .revoke { color: var(--danger); }
  .issued-credential { margin-bottom: 16px; border: 1px solid var(--accent); border-radius: var(--control-radius); background: var(--surface-raised); padding: 16px; }
  .credential-heading { display: flex; align-items: start; justify-content: space-between; gap: 12px; }
  .credential-heading h2 { margin: 3px 0 0; font-size: 15px; }
  .issued-credential > p { margin: 11px 0; color: var(--muted); font-size: 12px; line-height: 1.5; overflow-wrap: anywhere; }
  .issued-credential .credential-warning { color: var(--warning); }
  .token-field { display: block; margin: 12px 0 5px; font-size: 11px; font-weight: 600; }
  .token-row { display: flex; gap: 8px; }
  .token-row input { flex: 1; min-width: 0; font-family: var(--code); font-size: 11px; }
  .runner-feedback { display: flex; align-items: center; gap: 8px; margin: 0 0 14px; border: 1px solid var(--line); border-radius: var(--control-radius); padding: 10px 12px; font-size: 12px; line-height: 1.5; }
  .runner-feedback.error { color: var(--danger); background: var(--surface); }
  .runner-feedback.success { color: var(--success); background: var(--surface); }
  @media (max-width: 900px) { .runner-row { grid-template-columns: minmax(130px, 1fr) auto; } .runner-status { grid-column: 1 / 2; } .runner-actions { grid-column: 2; grid-row: 2; align-self: start; } }
  @media (max-width: 560px) { .runner-create-form { grid-template-columns: minmax(0, 1fr); } .runner-create-actions { justify-content: stretch; } .runner-create-actions .button { width: 100%; min-height: 42px; } .runner-row { grid-template-columns: minmax(0, 1fr) auto; gap: 8px; } .runner-status { grid-column: 1 / -1; } .runner-actions { grid-column: 1 / -1; grid-row: auto; justify-content: start; } .token-row { align-items: stretch; flex-direction: column; } }
</style>
