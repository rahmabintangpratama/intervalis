<script lang="ts">
  type IconName =
    | 'alert-triangle'
    | 'calendar'
    | 'chevron-down'
    | 'copy'
    | 'eye'
    | 'eye-off'
    | 'file-code'
    | 'info'
    | 'moon'
    | 'more-horizontal'
    | 'plus'
    | 'refresh'
    | 'settings'
    | 'workflow'
    | 'runs'
    | 'sun'
    | 'x';

  export let name: IconName;
  export let size: 'xs' | 'sm' | 'md' | 'lg' = 'md';
  export let strokeWidth = 1.75;
  export let className = '';
</script>

<svg
  class={'icon icon-' + size + (className ? ' ' + className : '')}
  class:icon-chevron={name === 'chevron-down'}
  class:icon-copy={name === 'copy'}
  viewBox="0 0 24 24"
  fill="none"
  stroke="currentColor"
  stroke-width={strokeWidth}
  stroke-linecap="round"
  stroke-linejoin="round"
  aria-hidden="true"
  focusable="false"
>
  {#if name === 'alert-triangle'}
    <path d="m10.3 3.9-8 14A2 2 0 0 0 4 21h16a2 2 0 0 0 1.7-3.1l-8-14a2 2 0 0 0-3.4 0Z" />
    <path d="M12 9v4m0 4h.01" />
  {:else if name === 'calendar'}
    <rect x="3" y="5" width="18" height="16" rx="2" />
    <path d="M16 3v4M8 3v4M3 10h18" />
  {:else if name === 'chevron-down'}
    <path d="m6 9 6 6 6-6" />
  {:else if name === 'copy'}
    <rect x="8" y="8" width="13" height="13" rx="2" />
    <path d="M16 8V5a2 2 0 0 0-2-2H5a2 2 0 0 0-2 2v9a2 2 0 0 0 2 2h3" />
  {:else if name === 'eye'}
    <path d="M2 12s3.6-7 10-7 10 7 10 7-3.6 7-10 7S2 12 2 12Z" />
    <circle cx="12" cy="12" r="3" />
  {:else if name === 'eye-off'}
    <path d="m3 3 18 18M10.6 10.6a2 2 0 0 0 2.8 2.8" />
    <path d="M9.9 5.2A10.8 10.8 0 0 1 12 5c6.4 0 10 7 10 7a17.7 17.7 0 0 1-3 4.1M6.2 6.2C3.5 8 2 12 2 12s3.6 7 10 7c1.4 0 2.7-.4 3.8-1" />
  {:else if name === 'file-code'}
    <path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8Z" />
    <path d="M14 2v6h6M10 13l-2 2 2 2m4-4 2 2-2 2" />
  {:else if name === 'info'}
    <circle cx="12" cy="12" r="10" />
    <path d="M12 11v5m0-8h.01" />
  {:else if name === 'moon'}
    <path d="M20.9 13A9 9 0 0 1 11 3.1 9 9 0 1 0 20.9 13Z" />
  {:else if name === 'more-horizontal'}
    <circle cx="5" cy="12" r="1" />
    <circle cx="12" cy="12" r="1" />
    <circle cx="19" cy="12" r="1" />
  {:else if name === 'plus'}
    <path d="M12 5v14M5 12h14" />
  {:else if name === 'refresh'}
    <path d="M20 7v5h-5M4 17v-5h5" />
    <path d="M5.64 9A7 7 0 0 1 17.66 6.34L20 8M4 16l2.34 1.66A7 7 0 0 0 18.36 15" />
  {:else if name === 'workflow'}
    <rect x="3" y="3" width="6" height="6" rx="1" />
    <rect x="15" y="15" width="6" height="6" rx="1" />
    <path d="M6 9v3a3 3 0 0 0 3 3h6m0 0v-3m0 3h3" />
  {:else if name === 'runs'}
    <path d="M4 19V5m0 14h16M8 15l3-4 3 2 5-7" />
  {:else if name === 'settings'}
    <circle cx="12" cy="12" r="3" />
    <path d="m19.4 15 .1.1a1.7 1.7 0 1 1-2.4 2.4l-.1-.1a1.7 1.7 0 0 0-2.9 1.2v.2a1.7 1.7 0 1 1-3.4 0v-.2a1.7 1.7 0 0 0-2.9-1.2l-.1.1a1.7 1.7 0 1 1-2.4-2.4l.1-.1a1.7 1.7 0 0 0-1.2-2.9H4a1.7 1.7 0 1 1 0-3.4h.2a1.7 1.7 0 0 0 1.2-2.9l-.1-.1a1.7 1.7 0 1 1 2.4-2.4l.1.1a1.7 1.7 0 0 0 2.9-1.2V4a1.7 1.7 0 1 1 3.4 0v.2a1.7 1.7 0 0 0 2.9 1.2l.1-.1a1.7 1.7 0 1 1 2.4 2.4l-.1.1a1.7 1.7 0 0 0 1.2 2.9h.2a1.7 1.7 0 1 1 0 3.4h-.2a1.7 1.7 0 0 0-1.2 2.9Z" />
  {:else if name === 'sun'}
    <circle cx="12" cy="12" r="4" />
    <path d="M12 2v2m0 16v2M4.93 4.93l1.41 1.41m11.32 11.32 1.41 1.41M2 12h2m16 0h2M4.93 19.07l1.41-1.41M17.66 6.34l1.41-1.41" />
  {:else if name === 'x'}
    <path d="m6 6 12 12M18 6 6 18" />
  {/if}
</svg>

<style>
  .icon { display: block; flex: 0 0 auto; overflow: visible; }
  .icon-xs { width: 12px; height: 12px; }
  .icon-sm { width: 16px; height: 16px; }
  .icon-md { width: 20px; height: 20px; }
  .icon-lg { width: 24px; height: 24px; }
  .icon-chevron { transition: transform 140ms ease; }
  :global(details[open] > summary .icon-chevron) { transform: rotate(180deg); }
</style>
