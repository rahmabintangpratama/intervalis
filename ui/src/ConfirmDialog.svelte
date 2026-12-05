<script lang="ts">
  export let open = false;
  export let title: string;
  export let description: string;
  export let resource = '';
  export let consequence = '';
  export let confirmLabel = 'Confirm';
  export let cancelLabel = 'Cancel';
  export let destructive = false;
  export let pending = false;
  export let error = '';
  export let onconfirm: () => void;
  export let oncancel: () => void;

  let dialog: HTMLDialogElement;
  let closingFromParent = false;

  $: if (dialog) {
    if (open && !dialog.open) dialog.showModal();
    else if (!open && dialog.open) {
      closingFromParent = true;
      dialog.close();
    }
  }

  function cancel(event: Event) {
    if (pending) {
      event.preventDefault();
      return;
    }
    oncancel();
  }

  function closed() {
    if (closingFromParent) {
      closingFromParent = false;
      return;
    }
    if (open && !pending) oncancel();
  }
</script>

<dialog bind:this={dialog} class="confirm-dialog" aria-labelledby="confirm-dialog-title" aria-describedby="confirm-dialog-description" oncancel={cancel} onclose={closed}>
  <form method="dialog" class="confirm-dialog-content" onsubmit={(event) => event.preventDefault()}>
    <div class="confirm-dialog-heading">
      <div>
        <p class="eyebrow">Confirm action</p>
        <h2 id="confirm-dialog-title">{title}</h2>
      </div>
    </div>
    <p id="confirm-dialog-description" class="confirm-description">{description}</p>
    {#if resource}<div class="confirm-resource"><span class="eyebrow">Affected resource</span><strong>{resource}</strong></div>{/if}
    {#if consequence}<p class="confirm-consequence">{consequence}</p>{/if}
    {#if error}<p class="confirm-error" role="alert">{error}</p>{/if}
    <div class="dialog-actions">
      <button type="button" class="button quiet" onclick={oncancel} disabled={pending}>{cancelLabel}</button>
      <button type="button" class="button" class:primary={!destructive} class:danger={destructive} onclick={onconfirm} disabled={pending} aria-busy={pending}>
        {pending ? 'Working…' : confirmLabel}
      </button>
    </div>
  </form>
</dialog>

<style>
  .confirm-dialog { width: min(100% - 32px, 460px); max-width: 460px; max-height: min(88dvh, 720px); overflow: auto; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface-raised); padding: 0; color: var(--ink); box-shadow: var(--shadow-dialog); }
  .confirm-dialog::backdrop { background: rgb(12 18 21 / 54%); }
  .confirm-dialog-content { padding: 20px; }
  .confirm-dialog-heading { display: flex; align-items: flex-start; justify-content: space-between; gap: 16px; }
  .confirm-dialog-heading h2 { margin: 4px 0 0; font-size: 17px; line-height: 1.35; }
  .confirm-description { margin: 14px 0; color: var(--muted); font-size: 13px; line-height: 1.5; }
  .confirm-resource { display: grid; gap: 5px; min-width: 0; border-top: 1px solid var(--line); border-bottom: 1px solid var(--line); padding: 11px 0; }
  .confirm-resource strong { overflow-wrap: anywhere; font-family: var(--code); font-size: 12px; font-weight: 500; }
  .confirm-consequence { margin: 13px 0 0; color: var(--muted); font-size: 12px; line-height: 1.5; }
  .confirm-error { margin: 13px 0 0; border-left: 2px solid var(--danger); padding: 7px 10px; color: var(--danger); font-size: 12px; line-height: 1.45; }
  .dialog-actions { display: flex; justify-content: flex-end; gap: 8px; margin-top: 20px; }
  .dialog-actions .button { min-height: 38px; }
  .button.danger { border-color: var(--danger); background: var(--danger); color: white; }
  .button.danger:hover:not(:disabled) { filter: brightness(.94); }
  @media (max-width: 560px) {
    .confirm-dialog { width: calc(100% - 24px); max-height: calc(100dvh - 24px - env(safe-area-inset-top) - env(safe-area-inset-bottom)); }
    .confirm-dialog-content { padding: 17px; }
    .dialog-actions { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1fr); gap: 10px; }
    .dialog-actions .button { min-height: 44px; }
  }
</style>
