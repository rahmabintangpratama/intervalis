<script lang="ts">
  import Icon from './lib/Icon.svelte';

  export let value = '';
  export let id = '';
  export let ariaLabel: string | undefined = undefined;
  export let autocomplete: import('svelte/elements').HTMLInputAttributes['autocomplete'] = 'off';
  export let minlength: number | undefined = undefined;
  export let required = false;
  export let disabled = false;
  export let placeholder = '';

  let visible = false;
</script>

<div class="visibility-input">
  <input
    {id}
    class="text-input"
    type={visible ? 'text' : 'password'}
    bind:value
    {autocomplete}
    {minlength}
    {required}
    {disabled}
    {placeholder}
    aria-label={ariaLabel}
  />
  <button
    class="visibility-toggle"
    type="button"
    aria-label={visible ? 'Hide ' + (ariaLabel ?? 'value') : 'Show ' + (ariaLabel ?? 'value')}
    aria-pressed={visible}
    {disabled}
    onclick={() => visible = !visible}
  ><Icon name={visible ? 'eye-off' : 'eye'} size="sm" /><span>{visible ? 'Hide' : 'Show'}</span></button>
</div>

<style>
  .visibility-input { position: relative; display: flex; min-width: 0; align-items: center; }
  .visibility-input .text-input { min-width: 0; padding-right: 84px; }
  .visibility-toggle { position: absolute; right: 5px; display: inline-flex; min-width: 70px; min-height: 34px; align-items: center; justify-content: center; gap: 5px; border: 0; border-radius: var(--control-radius); background: transparent; color: var(--muted); font: 11px/1 var(--ui); cursor: pointer; }
  .visibility-toggle:hover:not(:disabled) { background: var(--surface-raised); color: var(--ink); }
  .visibility-toggle:focus-visible { outline: 2px solid var(--accent); outline-offset: 1px; }
  .visibility-toggle:disabled { cursor: not-allowed; opacity: .55; }
</style>
