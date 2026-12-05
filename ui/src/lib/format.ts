import type { RunState } from './api';

export function stateLabel(state: RunState): string {
  const labels: Record<string, string> = {
    queued: 'Queued', starting: 'Starting', running: 'Running',
    succeeded: 'Succeeded', failed: 'Failed', cancel_requested: 'Cancellation requested',
    cancelled: 'Cancelled', unknown: 'Unknown outcome'
  };
  return labels[state] ?? state.replaceAll('_', ' ');
}

export function timeLabel(value?: string | null): string {
  if (!value) return 'Not recorded';
  const date = new Date(value);
  return Number.isNaN(date.valueOf()) ? value : new Intl.DateTimeFormat(undefined, {
    dateStyle: 'medium', timeStyle: 'short'
  }).format(date);
}

export function elapsed(start?: string, end?: string): string {
  if (!start) return 'Not started';
  const seconds = Math.max(0, Math.floor(((end ? new Date(end).valueOf() : Date.now()) - new Date(start).valueOf()) / 1000));
  if (!Number.isFinite(seconds)) return 'Not recorded';
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  return `${minutes}m ${seconds % 60}s`;
}

export function logText(value?: string | string[]): string {
  return Array.isArray(value) ? value.join('\n') : value ?? '';
}
