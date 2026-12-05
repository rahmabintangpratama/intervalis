<script lang="ts">
  export let value: string;
  export let label = 'identifier';

  let copyStatus = '';
  let copyTimer: ReturnType<typeof setTimeout> | undefined;
  let disclosure: HTMLDetailsElement;

  function positionFullID() {
    if (!disclosure?.open || window.innerWidth > 560) return;
    const panel = disclosure.querySelector<HTMLElement>('.identifier-full');
    if (!panel) return;
    const bounds = disclosure.getBoundingClientRect();
    const width = Math.min(420, window.innerWidth - 32);
    panel.style.width = `${width}px`;
    panel.style.left = `${Math.max(16, Math.min(bounds.left, window.innerWidth - width - 16))}px`;
    panel.style.top = `${Math.min(bounds.bottom + 4, window.innerHeight - panel.offsetHeight - 16)}px`;
  }

  async function copyValue() {
    try {
      await navigator.clipboard.writeText(value);
      copyStatus = 'Copied';
    } catch {
      copyStatus = 'Copy unavailable';
    }
    if (copyTimer) clearTimeout(copyTimer);
    copyTimer = setTimeout(() => copyStatus = '', 2200);
  }
</script>

<div class="identifier-value">
  <code class="identifier-short" title={value}>{value}</code>
  <details class="identifier-disclosure" bind:this={disclosure} ontoggle={positionFullID}>
    <summary>Full ID</summary>
    <code class="identifier-full">{value}</code>
  </details>
  <button type="button" class="identifier-copy" onclick={copyValue} aria-label={'Copy ' + label} title={'Copy ' + label}>Copy</button>
  <span class="sr-only" aria-live="polite">{copyStatus}</span>
</div>

<style>
  .identifier-value { display: flex; min-width: 0; align-items: center; gap: 7px; color: var(--muted); }
  .identifier-short { display: block; min-width: 0; overflow: hidden; color: inherit; font: 10px/1.5 var(--code); text-overflow: ellipsis; white-space: nowrap; }
  .identifier-disclosure { position: relative; flex: 0 0 auto; font-size: 10px; }
  .identifier-disclosure summary { min-height: 28px; display: flex; align-items: center; color: var(--accent); cursor: pointer; list-style: none; white-space: nowrap; }
  .identifier-disclosure summary::-webkit-details-marker { display: none; }
  .identifier-disclosure summary::after { margin-left: 4px; color: var(--muted); content: '⌄'; }
  .identifier-full { position: absolute; z-index: 10; top: calc(100% + 4px); left: 0; display: block; width: min(calc(100vw - 48px), 420px); overflow-wrap: anywhere; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface-raised); padding: 9px; color: var(--ink); font: 10px/1.55 var(--code); box-shadow: var(--shadow-dialog); }
  .identifier-copy { min-height: 28px; flex: 0 0 auto; border: 0; border-radius: var(--control-radius); background: transparent; padding: 0 5px; color: var(--accent); font: 10px/1 var(--ui); cursor: pointer; }
  .identifier-copy:hover { background: var(--accent-soft); }
  .identifier-copy:focus-visible, .identifier-disclosure summary:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
  .sr-only { position: absolute; width: 1px; height: 1px; overflow: hidden; clip: rect(0, 0, 0, 0); clip-path: inset(50%); white-space: nowrap; }
  @media (max-width: 560px) {
    .identifier-copy, .identifier-disclosure summary { min-height: 44px; }
    .identifier-disclosure[open] .identifier-full { position: fixed; top: 16px; left: 16px; right: auto; width: min(calc(100vw - 32px), 420px); }
  }
</style>
