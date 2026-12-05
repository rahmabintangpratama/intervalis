<script lang="ts">
  import { onMount } from 'svelte';
  import ConfirmDialog from './ConfirmDialog.svelte';
  import {
    ApiError, type IntervalisApi, type ScheduleInput, type SchedulePreviewInput, type ScheduleRecord,
    type ScheduledOccurrence, type SchedulePreviewItem, type ScheduleRevision, type WorkflowVersion
  } from './lib/api';
  import { timeLabel } from './lib/format';
  import Icon from './lib/Icon.svelte';

  export let api: IntervalisApi;
  export let path = '/schedules';
  export let navigate: (destination: string) => void;
  export let onConnect: () => void;
  export let authRevision = 0;
  export let canOperate = true;

  type PublishedVersionOption = { id: string; label: string };
  let initialized = false;
  let routeKey = '';
  let loading = false;
  let saving = false;
  let error = '';
  let success = '';
  let schedules: ScheduleRecord[] = [];
  let occurrences: ScheduledOccurrence[] = [];
  let revisions: ScheduleRevision[] = [];
  let revisionError = '';
  let editingSchedule = false;
  let publishedVersions: PublishedVersionOption[] = [];
  let formName = '';
  let workflowVersionId = '';
  let workflowInputsText = '{}';
  let excludedDatesText = '';
  let excludedDatesError = '';
  let kind: ScheduleInput['kind'] = 'cron';
  let cronExpression = '0 * * * *';
  let intervalSeconds = 3600;
  let timezone = Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC';
  let startsAtLocal = '';
  let onceAtLocal = '';
  let misfirePolicy: ScheduleInput['misfire_policy'] = 'catch_up';
  let misfireGraceSeconds = 60;
  let catchupLimit = 3;
  let overlapPolicy: ScheduleInput['overlap_policy'] = 'forbid';
  let maxConcurrent = 1;
  let previewLoading = false;
  let previewError = '';
  let previewItems: SchedulePreviewItem[] = [];
  let previewInputKey = '';
  let backfillFromLocal = localInputAt(new Date(Date.now() - 24 * 60 * 60_000), timezone);
  let backfillThroughLocal = localInputAt(new Date(), timezone);
  let backfillPreview: { from: Date; through: Date; items: SchedulePreviewItem[]; overLimit: boolean } | null = null;
  let backfillPreviewLoading = false;
  let backfillPreviewError = '';
  let backfillPreviewKey = '';
  let backfillConfirmation: { from: Date; through: Date; items: SchedulePreviewItem[] } | null = null;
  let backfillPending = false;
  let backfillError = '';

  $: segments = path.split('/').filter(Boolean);
  $: resourceId = segments[1] && segments[1] !== 'new' ? segments[1] : '';
  $: isNew = segments[1] === 'new';
  $: mode = isNew ? 'new' : resourceId ? 'detail' : 'list';
  $: selectedSchedule = schedules.find((item) => item.id === resourceId) ?? null;
  $: title = mode === 'new' ? 'New schedule' : mode === 'detail' ? 'Schedule details' : 'Schedules';
  $: backfillInputKey = JSON.stringify([selectedSchedule?.id, selectedSchedule?.excluded_dates ?? [], backfillFromLocal, backfillThroughLocal]);
  $: if (backfillPreviewKey && backfillPreviewKey !== backfillInputKey) {
    backfillPreview = null;
    backfillPreviewKey = '';
    backfillPreviewError = '';
    backfillError = '';
    backfillConfirmation = null;
  }
  $: schedulePreviewKey = JSON.stringify([kind, cronExpression, intervalSeconds, timezone, startsAtLocal, onceAtLocal, excludedDatesText]);
  $: if (previewInputKey && previewInputKey !== schedulePreviewKey) {
    previewInputKey = '';
    previewItems = [];
    previewError = '';
  }

  onMount(() => {
    initialized = true;
    routeKey = path + '|' + authRevision;
    void loadRoute();
  });

  $: if (initialized && routeKey !== path + '|' + authRevision) {
    routeKey = path + '|' + authRevision;
    void loadRoute();
  }

  function errorText(value: unknown): string {
    return value instanceof Error ? value.message : 'An unexpected error occurred.';
  }

  function initForm() {
    const zone = timezone;
    formName = '';
    workflowVersionId = '';
    workflowInputsText = '{}';
    excludedDatesText = '';
    excludedDatesError = '';
    kind = 'cron';
    cronExpression = '0 * * * *';
    intervalSeconds = 3600;
    startsAtLocal = localInputAt(new Date(Date.now() + 5 * 60_000), zone);
    onceAtLocal = localInputAt(new Date(Date.now() + 60 * 60_000), zone);
    misfirePolicy = 'catch_up';
    misfireGraceSeconds = 60;
    catchupLimit = 3;
    overlapPolicy = 'forbid';
    maxConcurrent = 1;
  }

  async function loadPublishedVersions() {
    const records = await api.listWorkflows();
    const details = await Promise.all(records.map((record) => api.getWorkflow(record.id)));
    publishedVersions = details.flatMap((record) => (record.versions ?? [])
      .filter((version: WorkflowVersion) => !!version.published_at)
      .map((version) => ({
        id: version.id,
        label: record.name + ' v' + version.version
      })));
  }

  async function loadRoute() {
    loading = true;
    error = '';
    success = '';
    try {
      schedules = await api.listSchedules();
      if (mode === 'new') {
        initForm();
        await loadPublishedVersions();
      } else if (mode === 'detail') {
        const record = schedules.find((item) => item.id === resourceId);
        editingSchedule = false;
        occurrences = record ? await api.listScheduleOccurrences(record.id) : [];
        revisions = [];
        revisionError = '';
        if (record) {
          try { revisions = await api.listScheduleRevisions(record.id); }
          catch (value) {
            revisionError = errorText(value);
            if (value instanceof ApiError && value.status === 401) onConnect();
          }
        }
      } else {
        occurrences = [];
      }
    } catch (value) {
      error = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally {
      loading = false;
    }
  }

  function partsInZone(date: Date, zone: string) {
    const fields = new Intl.DateTimeFormat('en-US', {
      timeZone: zone, year: 'numeric', month: '2-digit', day: '2-digit',
      hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23'
    }).formatToParts(date);
    return Object.fromEntries(fields.filter((part) => part.type !== 'literal').map((part) => [part.type, Number(part.value)])) as Record<string, number>;
  }

  function localInputAt(date: Date, zone: string): string {
    const p = partsInZone(date, zone);
    return `${p.year}-${String(p.month).padStart(2, '0')}-${String(p.day).padStart(2, '0')}T${String(p.hour).padStart(2, '0')}:${String(p.minute).padStart(2, '0')}`;
  }

  function localTimeToIso(value: string, zone: string): string {
    const match = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})$/.exec(value);
    if (!match) throw new Error('Choose a valid local date and time.');
    const desired = [Number(match[1]), Number(match[2]), Number(match[3]), Number(match[4]), Number(match[5])];
    const wallClock = Date.UTC(desired[0], desired[1] - 1, desired[2], desired[3], desired[4]);
    const offsets = new Set<number>();
    for (let hours = -36; hours <= 36; hours += 3) {
      const probe = wallClock + hours * 60 * 60_000;
      const p = partsInZone(new Date(probe), zone);
      offsets.add(Date.UTC(p.year, p.month - 1, p.day, p.hour, p.minute, p.second) - probe);
    }
    const candidates = [...offsets]
      .map((offset) => wallClock - offset)
      .filter((instant) => {
        const p = partsInZone(new Date(instant), zone);
        return p.year === desired[0] && p.month === desired[1] && p.day === desired[2] && p.hour === desired[3] && p.minute === desired[4];
      });
    if (!candidates.length) throw new Error('That local time does not exist in the selected timezone because of a clock change. Choose another time.');
    return new Date(Math.min(...candidates)).toISOString();
  }

  function validTimezone(value: string): boolean {
    try { new Intl.DateTimeFormat('en-US', { timeZone: value }).format(); return true; }
    catch { return false; }
  }

  function parseExcludedDates(value: string): string[] {
    const dates = value.split(/\r?\n/).map((date) => date.trim()).filter(Boolean);
    if (dates.length > 366) throw new Error('Enter no more than 366 excluded dates.');
    const seen = new Set<string>();
    for (const date of dates) {
      if (!/^\d{4}-\d{2}-\d{2}$/.test(date)) {
        throw new Error(`“${date}” must use YYYY-MM-DD format.`);
      }
      const parsed = new Date(`${date}T00:00:00.000Z`);
      if (!Number.isFinite(parsed.valueOf()) || parsed.toISOString().slice(0, 10) !== date) {
        throw new Error(`“${date}” is not a valid calendar date.`);
      }
      if (seen.has(date)) throw new Error(`“${date}” is listed more than once.`);
      seen.add(date);
    }
    return [...seen].sort();
  }

  function previewOutcome(item: SchedulePreviewItem): string {
    return item.excluded || item.reason === 'calendar_exception'
      ? 'Skipped by calendar exception'
      : 'Nominal occurrence';
  }

  function occurrenceReason(reason?: string): string {
    if (reason === 'calendar_exception') return 'Skipped by calendar exception';
    return reason ?? '';
  }

  function calendarExcludedCount(items: SchedulePreviewItem[]): number {
    return items.filter((item) => item.excluded || item.reason === 'calendar_exception').length;
  }

  function dateInTimezone(value?: string | null, zone?: string): string {
    if (!value) return 'Not scheduled';
    try {
      return new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short', timeZone: zone || 'UTC' }).format(new Date(value));
    } catch { return timeLabel(value); }
  }

  function schedulePattern(item: ScheduleRecord): string {
    if (item.kind === 'cron') return item.cron_expression || 'Cron expression unavailable';
    if (item.kind === 'interval') return `Every ${item.interval_seconds ?? '—'} seconds`;
    return item.once_at ? `Once · ${dateInTimezone(item.once_at, item.timezone)}` : 'One-time';
  }

  async function previewOccurrences() {
    previewError = '';
    previewItems = [];
    const inputKey = schedulePreviewKey;
    previewInputKey = inputKey;
    if (!validTimezone(timezone.trim())) {
      previewError = 'Enter a valid IANA timezone before previewing.';
      return;
    }
    let excludedDates: string[];
    try {
      excludedDates = parseExcludedDates(excludedDatesText);
      excludedDatesError = '';
    } catch (value) {
      excludedDatesError = errorText(value);
      previewError = excludedDatesError;
      return;
    }
    try {
      const startAt = localTimeToIso(kind === 'once' ? onceAtLocal : startsAtLocal, timezone.trim());
      const input: SchedulePreviewInput = {
        kind, timezone: timezone.trim(), starts_at: startAt, count: 5, excluded_dates: excludedDates
      };
      if (kind === 'cron') input.cron_expression = cronExpression.trim();
      if (kind === 'interval') input.interval_seconds = Number(intervalSeconds);
      if (kind === 'once') input.once_at = startAt;
      previewLoading = true;
      const items = await api.previewSchedule(input);
      if (inputKey === schedulePreviewKey) previewItems = items;
    } catch (value) {
      if (inputKey === schedulePreviewKey) previewError = errorText(value);
    } finally {
      previewLoading = false;
    }
  }

  async function beginEditSchedule(record: ScheduleRecord) {
    error = '';
    success = '';
    try {
      await loadPublishedVersions();
      formName = record.name;
      workflowVersionId = record.workflow_version_id;
      workflowInputsText = JSON.stringify(record.inputs ?? {}, null, 2);
      excludedDatesText = (record.excluded_dates ?? []).join('\n');
      excludedDatesError = '';
      kind = record.kind as ScheduleInput['kind'];
      cronExpression = record.cron_expression ?? '';
      intervalSeconds = record.interval_seconds ?? 3600;
      timezone = record.timezone;
      startsAtLocal = localInputAt(new Date(record.starts_at), record.timezone);
      onceAtLocal = localInputAt(new Date(record.once_at ?? record.starts_at), record.timezone);
      misfirePolicy = record.misfire_policy as ScheduleInput['misfire_policy'];
      misfireGraceSeconds = record.misfire_grace_seconds;
      catchupLimit = record.catchup_limit;
      overlapPolicy = record.overlap_policy as ScheduleInput['overlap_policy'];
      maxConcurrent = record.max_concurrent;
      editingSchedule = true;
    } catch (value) {
      error = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    }
  }

  function cancelEditSchedule() {
    editingSchedule = false;
    error = '';
    excludedDatesError = '';
    previewItems = [];
    previewInputKey = '';
  }

  async function submitSchedule(event: SubmitEvent) {
    event.preventDefault();
    error = '';
    success = '';
    if (!workflowVersionId) { error = 'Select a published workflow version.'; return; }
    let excludedDates: string[];
    try {
      excludedDates = parseExcludedDates(excludedDatesText);
      excludedDatesError = '';
    } catch (value) {
      excludedDatesError = errorText(value);
      error = excludedDatesError;
      return;
    }
    let workflowInputs: Record<string, unknown>;
    try {
      const value: unknown = JSON.parse(workflowInputsText);
      if (!value || typeof value !== 'object' || Array.isArray(value)) throw new Error('Workflow inputs must be a JSON object.');
      if (new TextEncoder().encode(JSON.stringify(value)).byteLength > 32 * 1024) throw new Error('Workflow inputs must be 32 KiB or smaller.');
      workflowInputs = value as Record<string, unknown>;
    } catch (value) {
      error = errorText(value);
      return;
    }
    if (!validTimezone(timezone.trim())) { error = 'Enter a valid IANA timezone, such as Europe/Paris or America/Chicago.'; return; }
    if (kind === 'cron' && !cronExpression.trim()) { error = 'Enter a five-field cron expression.'; return; }
    if (kind === 'interval' && (!Number.isInteger(intervalSeconds) || intervalSeconds < 1 || intervalSeconds > 31_536_000)) {
      error = 'Interval must be between 1 second and 365 days.';
      return;
    }
    if (!Number.isInteger(misfireGraceSeconds) || misfireGraceSeconds < 0 || misfireGraceSeconds > 86400) {
      error = 'Misfire grace must be between 0 and 86400 seconds.';
      return;
    }
    if (!Number.isInteger(catchupLimit) || catchupLimit < 1 || catchupLimit > 100) {
      error = 'Catch-up limit must be between 1 and 100.';
      return;
    }
    if (!Number.isInteger(maxConcurrent) || maxConcurrent < 1 || maxConcurrent > 100) {
      error = 'Maximum concurrency must be between 1 and 100.';
      return;
    }
    let startsAt: string;
    let onceAt: string | undefined;
    try {
      startsAt = localTimeToIso(kind === 'once' ? onceAtLocal : startsAtLocal, timezone.trim());
      if (kind === 'once') onceAt = startsAt;
    } catch (value) {
      error = errorText(value);
      return;
    }

    const input: ScheduleInput = {
      name: formName.trim(), workflow_version_id: workflowVersionId, kind, inputs: workflowInputs,
      excluded_dates: excludedDates,
      timezone: timezone.trim(), starts_at: startsAt,
      misfire_policy: misfirePolicy, misfire_grace_seconds: misfireGraceSeconds,
      catchup_limit: catchupLimit, overlap_policy: overlapPolicy,
      max_concurrent: overlapPolicy === 'forbid' ? 1 : maxConcurrent
    };
    if (kind === 'cron') input.cron_expression = cronExpression.trim();
    if (kind === 'interval') input.interval_seconds = intervalSeconds;
    if (onceAt) input.once_at = onceAt;

    saving = true;
    try {
      if (editingSchedule && selectedSchedule) {
        const updated = await api.updateSchedule(selectedSchedule.id, input);
        schedules = schedules.map((item) => item.id === updated.id ? updated : item);
        editingSchedule = false;
        success = 'Schedule updated. Previously recorded occurrences and runs remain unchanged.';
        try { revisions = await api.listScheduleRevisions(updated.id); revisionError = ''; }
        catch (value) { revisionError = errorText(value); }
      } else {
        const created = await api.createSchedule(input);
        navigate('/schedules/' + encodeURIComponent(created.id));
      }
    } catch (value) {
      error = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { saving = false; }
  }

  async function toggleEnabled(record: ScheduleRecord) {
    saving = true;
    error = '';
    success = '';
    try {
      const updated = await api.setScheduleEnabled(record.id, !record.enabled);
      schedules = schedules.map((item) => item.id === updated.id ? updated : item);
      success = updated.enabled ? 'Schedule enabled.' : 'Schedule paused.';
    } catch (value) {
      error = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { saving = false; }
  }

  function validateBackfillRange(): { from: Date; through: Date } | null {
    backfillError = '';
    const from = new Date(backfillFromLocal);
    const through = new Date(backfillThroughLocal);
    if (!Number.isFinite(from.valueOf()) || !Number.isFinite(through.valueOf()) || through <= from) {
      backfillError = 'Choose a valid local time range with an end after its start.';
      return null;
    }
    if (through.valueOf() - from.valueOf() > 31 * 24 * 60 * 60_000) {
      backfillError = 'A backfill range can cover at most 31 days.';
      return null;
    }
    return { from, through };
  }

  async function loadBackfillPreview() {
    if (!selectedSchedule || backfillPreviewLoading) return;
    const range = validateBackfillRange();
    if (!range) return;
    backfillPreview = null;
    backfillPreviewError = '';
    backfillConfirmation = null;
    const inputKey = backfillInputKey;
    backfillPreviewLoading = true;
    try {
      const items = await previewBackfillOccurrences(selectedSchedule, range.from, range.through);
      if (inputKey === backfillInputKey) {
        backfillPreview = { ...range, items: items.slice(0, 100), overLimit: items.length > 100 };
        backfillPreviewKey = inputKey;
      }
    } catch (value) {
      if (inputKey === backfillInputKey) backfillPreviewError = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { backfillPreviewLoading = false; }
  }

  async function previewBackfillOccurrences(schedule: ScheduleRecord, from: Date, through: Date): Promise<SchedulePreviewItem[]> {
    const kind = schedule.kind as SchedulePreviewInput['kind'];
    const scheduleStart = new Date(schedule.starts_at);
    const intervalMs = kind === 'interval' ? (schedule.interval_seconds ?? 0) * 1000 : 0;
    if (!Number.isFinite(scheduleStart.valueOf())) throw new Error('The schedule start time is unavailable.');
    if (kind === 'interval' && (!Number.isFinite(intervalMs) || intervalMs < 1000)) {
      throw new Error('The schedule interval is unavailable.');
    }

    let startsAt: Date;
    if (kind === 'once') {
      startsAt = scheduleStart;
    } else if (kind === 'interval') {
      const first = scheduleStart.valueOf() >= from.valueOf()
        ? scheduleStart.valueOf()
        : scheduleStart.valueOf() + Math.ceil((from.valueOf() - scheduleStart.valueOf()) / intervalMs) * intervalMs;
      startsAt = new Date(first);
    } else {
      // Backfill includes a cron instant at `from`; the preview API starts strictly after `starts_at`.
      startsAt = new Date(Math.max(scheduleStart.valueOf(), from.valueOf() - 1));
    }

    const result: SchedulePreviewItem[] = [];
    let done = false;
    while (!done && result.length <= 100) {
      const count = Math.min(20, 101 - result.length);
      const request: SchedulePreviewInput = {
        kind, timezone: schedule.timezone, starts_at: startsAt.toISOString(), count,
        excluded_dates: schedule.excluded_dates ?? []
      };
      if (kind === 'cron') request.cron_expression = schedule.cron_expression ?? '';
      if (kind === 'interval') request.interval_seconds = schedule.interval_seconds ?? 0;
      if (kind === 'once') request.once_at = schedule.once_at ?? schedule.starts_at;
      const batch = await api.previewSchedule(request);
      if (!batch.length) break;
      let advanced = false;
      for (const occurrence of batch) {
        const instant = new Date(occurrence.occurrence_at);
        if (!Number.isFinite(instant.valueOf())) throw new Error('The schedule preview returned an invalid occurrence time.');
        if (instant >= through) { done = true; break; }
        if (instant >= from) {
          result.push(occurrence);
          advanced = true;
          if (result.length > 100) { done = true; break; }
        }
      }
      if (kind === 'once' || done || batch.length < count) break;
      const last = new Date(batch[batch.length - 1].occurrence_at);
      if (!advanced && last < from) {
        startsAt = kind === 'interval' ? new Date(last.valueOf() + intervalMs) : last;
      } else {
        startsAt = kind === 'interval' ? new Date(last.valueOf() + intervalMs) : last;
      }
      if (!Number.isFinite(startsAt.valueOf()) || startsAt <= last && kind === 'interval') {
        throw new Error('The schedule preview could not advance through the selected range.');
      }
    }
    return result;
  }

  function askBackfill() {
    const range = validateBackfillRange();
    if (!range || !selectedSchedule) return;
    if (!backfillPreview || backfillPreviewKey !== backfillInputKey || backfillPreview.overLimit) {
      backfillError = backfillPreview?.overLimit
        ? 'The selected range contains more than 100 nominal occurrences. Narrow the range before creating a backfill.'
        : 'Preview the selected range before reviewing the backfill.';
      return;
    }
    backfillConfirmation = { ...range, items: backfillPreview.items };
  }

  async function confirmBackfill() {
    if (!backfillConfirmation || !selectedSchedule || backfillPending) return;
    if (backfillPreviewKey !== backfillInputKey || backfillConfirmation.items.length !== backfillPreview?.items.length) {
      backfillError = 'The selected range changed. Preview it again before creating the backfill.';
      backfillConfirmation = null;
      return;
    }
    backfillPending = true;
    backfillError = '';
    try {
      const result = await api.backfillSchedule(selectedSchedule.id, {
        from: backfillConfirmation.from.toISOString(),
        through: backfillConfirmation.through.toISOString(),
        limit: 100
      });
      backfillConfirmation = null;
      success = `Backfill complete: ${result.queued} ${result.queued === 1 ? 'occurrence queued' : 'occurrences queued'}, ${result.skipped_calendar} skipped by calendar exceptions, ${result.skipped_overlap} skipped by overlap limits, ${result.already_recorded} already recorded.`;
      try { occurrences = await api.listScheduleOccurrences(selectedSchedule.id); }
      catch (value) { error = `Backfill was committed, but occurrence history could not refresh: ${errorText(value)}`; }
    } catch (value) {
      backfillError = errorText(value);
      if (value instanceof ApiError && value.status === 401) onConnect();
    } finally { backfillPending = false; }
  }
</script>

<section class="schedule-center">
  <div class="page-heading">
    <div><p class="eyebrow">Recurring automation</p><h1>{mode === 'detail' && selectedSchedule ? selectedSchedule.name : title}</h1><p class="page-description">{editingSchedule ? 'Update the schedule configuration and preview its future occurrences.' : 'Attach a published workflow version to a durable schedule.'}</p></div>
    {#if mode === 'list' && canOperate}<button class="button primary" onclick={() => navigate('/schedules/new')}>Create schedule</button>{/if}
  </div>

  {#if error}<div class="schedule-alert error" role="alert"><div><strong>Schedule request failed</strong><p>{error}</p></div>{#if mode !== 'new'}<button class="button quiet compact" onclick={loadRoute}>Try again</button>{/if}</div>{/if}
  {#if success}<div class="schedule-alert success" role="status">{success}</div>{/if}

  {#if loading}
    <div class="loading-state" role="status"><span class="spinner" aria-hidden="true"></span><span>Loading schedules</span></div>
  {:else if mode === 'list'}
    {#if !schedules.length && !error}
      <section class="schedule-empty"><h2>No schedules configured</h2><p>{canOperate ? 'Create a cron, fixed-interval, or one-time schedule for a published workflow version.' : 'No schedules are configured for this instance.'}</p>{#if canOperate}<button class="button primary" onclick={() => navigate('/schedules/new')}>Create schedule</button>{/if}</section>
    {:else if schedules.length}
      <div class="schedule-list" aria-label="Schedules">
        {#each schedules as item (item.id)}
          <article class="schedule-row">
            <div class="schedule-row-main"><a class="schedule-name" href={'/schedules/' + item.id} onclick={(event) => { event.preventDefault(); navigate('/schedules/' + encodeURIComponent(item.id)); }}>{item.name}</a><span class="schedule-pattern mono">{schedulePattern(item)}</span></div>
            <div class="schedule-cell"><span class="schedule-label">Workflow version</span><span class="mono schedule-id">{item.workflow_version_id}</span></div>
            <div class="schedule-cell"><span class="schedule-label">Next occurrence</span><span>{dateInTimezone(item.next_run_at, item.timezone)}</span></div>
            <div class="schedule-status"><span class="state-text" class:success={item.enabled}><span class="state-dot"></span>{item.enabled ? 'Enabled' : 'Paused'}</span><button class="button quiet compact" onclick={() => navigate('/schedules/' + encodeURIComponent(item.id))}>Details</button></div>
          </article>
        {/each}
      </div>
      <p class="schedule-policy-note">Enabled schedules are eligible for the Core schedule loop. Each occurrence follows the configured misfire and overlap policies.</p>
    {/if}
  {:else if mode === 'new' && !canOperate}
    <section class="schedule-empty"><h2>Operator access required</h2><p>Your account can inspect schedules but cannot create them.</p></section>
  {:else if mode === 'new' || (mode === 'detail' && editingSchedule)}
    <form class="schedule-form" onsubmit={submitSchedule}>
      <section class="schedule-panel">
        <div class="schedule-panel-heading"><div><h2>Schedule definition</h2><p>{editingSchedule ? 'Changes affect future schedule generation. Recorded occurrences and workflow runs keep their original configuration.' : 'Schedules pin an immutable published workflow version and are enabled immediately after creation.'}</p></div></div>
        <div class="schedule-grid">
          <div class="schedule-field full"><label for="schedule-name">Name</label><input id="schedule-name" class="text-input" bind:value={formName} maxlength="120" required /></div>
          <div class="schedule-field full"><label for="workflow-version">Published workflow version</label><div class="schedule-select-wrap"><select id="workflow-version" class="text-input select-control" bind:value={workflowVersionId} required disabled={!publishedVersions.length}><option value="">Choose a published workflow version</option>{#each publishedVersions as version (version.id)}<option value={version.id}>{version.label}</option>{/each}</select><Icon className="select-indicator" name="chevron-down" size="sm" /></div>{#if !publishedVersions.length}<small>Publish a workflow version before creating a schedule. <a href="/workflows" onclick={(event) => { event.preventDefault(); navigate('/workflows'); }}>Open workflows</a></small>{/if}</div>
          <div class="schedule-field full"><label for="schedule-inputs">Workflow inputs (JSON object)</label><textarea id="schedule-inputs" class="code-editor json-editor" bind:value={workflowInputsText} spellcheck="false" aria-describedby="schedule-inputs-help"></textarea><small id="schedule-inputs-help">These values are pinned to each occurrence and feed workflow input mappings. Core validates required mappings and task parameter types. Maximum 32 KiB.</small></div>
          <div class="schedule-field"><label for="schedule-kind">Trigger type</label><div class="schedule-select-wrap"><select id="schedule-kind" class="text-input select-control" bind:value={kind}><option value="cron">Cron</option><option value="interval">Fixed interval</option><option value="once">One-time</option></select><Icon className="select-indicator" name="chevron-down" size="sm" /></div></div>
          <div class="schedule-field"><label for="schedule-timezone">Timezone</label><input id="schedule-timezone" class="text-input" bind:value={timezone} placeholder="America/Chicago" required /><small>Use an IANA timezone. Times are entered as wall-clock values in this zone. Repeated clock times use the earlier instant; nonexistent times are rejected.</small></div>
          {#if kind === 'cron'}
            <div class="schedule-field full"><label for="schedule-cron">Five-field cron expression</label><input id="schedule-cron" class="text-input mono" bind:value={cronExpression} placeholder="0 9 * * 1-5" required /><small>Minute, hour, day of month, month, day of week. The next occurrence is after the start time.</small></div>
            <div class="schedule-field"><label for="schedule-starts-at">Start after</label><input id="schedule-starts-at" class="text-input" type="datetime-local" bind:value={startsAtLocal} required /><small>Only cron occurrences after this local time are eligible.</small></div>
          {:else if kind === 'interval'}
            <div class="schedule-field"><label for="schedule-interval">Interval</label><div class="number-suffix"><input id="schedule-interval" class="text-input" type="number" min="1" max="31536000" step="1" bind:value={intervalSeconds} required /><span>seconds</span></div><small>Allowed range: 1 second to 365 days.</small></div>
            <div class="schedule-field"><label for="schedule-starts-at">First eligible time</label><input id="schedule-starts-at" class="text-input" type="datetime-local" bind:value={startsAtLocal} required /></div>
          {:else}
            <div class="schedule-field full"><label for="schedule-once-at">Run at</label><input id="schedule-once-at" class="text-input" type="datetime-local" bind:value={onceAtLocal} required /><small>If the selected time is in the past, the misfire policy determines whether it runs or is skipped.</small></div>
          {/if}
          <div class="schedule-field full">
            <label for="schedule-excluded-dates">Excluded local dates</label>
            <textarea id="schedule-excluded-dates" class="text-input excluded-dates-editor" bind:value={excludedDatesText} rows="4" maxlength="4025" spellcheck="false" aria-invalid={excludedDatesError ? 'true' : undefined} aria-describedby={excludedDatesError ? 'schedule-excluded-dates-help schedule-excluded-dates-error' : 'schedule-excluded-dates-help'} oninput={() => excludedDatesError = ''}></textarea>
            <small id="schedule-excluded-dates-help">One YYYY-MM-DD date per line, interpreted in {timezone || 'the selected timezone'}. Up to 366 unique dates. Matching nominal occurrences are recorded as skipped for automatic scheduling and backfill. Edits affect only future occurrences; recorded history stays unchanged.</small>
            {#if excludedDatesError}<p id="schedule-excluded-dates-error" class="preview-error" role="alert">{excludedDatesError}</p>{/if}
          </div>
        </div>
      </section>
      <section class="schedule-panel preview-panel" aria-labelledby="schedule-preview-title">
        <div class="schedule-panel-heading"><div><h2 id="schedule-preview-title">Upcoming occurrences</h2><p>Preview nominal schedule times. Misfire, overlap, and runner capacity can affect actual execution.</p></div><button type="button" class="button quiet compact" onclick={previewOccurrences} disabled={previewLoading}>{previewLoading ? 'Calculating…' : 'Preview times'}</button></div>
        {#if previewError}<p class="preview-error" role="alert">{previewError}</p>{/if}
        {#if previewItems.length}<ol class="preview-list" aria-live="polite">{#each previewItems as item, index (`${item.occurrence_at}-${index}`)}<li class:excluded={item.excluded}><span><span>Occurrence {index + 1}</span><small class="preview-outcome">{previewOutcome(item)}</small></span><time datetime={item.occurrence_at}>{dateInTimezone(item.occurrence_at, timezone)}</time></li>{/each}</ol>{/if}
      </section>
      <section class="schedule-panel">
        <div class="schedule-panel-heading"><div><h2>Misfire and overlap policy</h2><p>The scheduler advances its occurrence cursor independently of the workflow result.</p></div></div>
        <div class="schedule-grid">
          <div class="schedule-field"><label for="misfire-policy">Misfire policy</label><div class="schedule-select-wrap"><select id="misfire-policy" class="text-input select-control" bind:value={misfirePolicy}><option value="catch_up">Catch up</option><option value="skip">Skip</option></select><Icon className="select-indicator" name="chevron-down" size="sm" /></div><small>{misfirePolicy === 'catch_up' ? 'When occurrences exceed the grace window, enqueue up to the catch-up limit; skip further overdue occurrences.' : 'Skip occurrences that exceed the grace window.'}</small></div>
          <div class="schedule-field"><label for="misfire-grace">Misfire grace</label><div class="number-suffix"><input id="misfire-grace" class="text-input" type="number" min="0" max="86400" step="1" bind:value={misfireGraceSeconds} required /><span>seconds</span></div><small>Grace window for delayed occurrences, from 0 to 86400 seconds.</small></div>
          {#if misfirePolicy === 'catch_up'}<div class="schedule-field"><label for="catchup-limit">Catch-up limit</label><input id="catchup-limit" class="text-input" type="number" min="1" max="100" step="1" bind:value={catchupLimit} required /><small>Maximum consecutive overdue occurrences admitted during catch-up.</small></div>{/if}
          <div class="schedule-field"><label for="overlap-policy">Overlap policy</label><div class="schedule-select-wrap"><select id="overlap-policy" class="text-input select-control" bind:value={overlapPolicy}><option value="forbid">Forbid overlap</option><option value="allow">Allow bounded overlap</option></select><Icon className="select-indicator" name="chevron-down" size="sm" /></div><small>{overlapPolicy === 'forbid' ? 'At most one queued or running occurrence is allowed; overlapping occurrences are skipped.' : 'Permit multiple active occurrences up to the configured concurrency limit.'}</small></div>
          {#if overlapPolicy === 'allow'}<div class="schedule-field"><label for="max-concurrent">Maximum concurrent occurrences</label><input id="max-concurrent" class="text-input" type="number" min="1" max="100" step="1" bind:value={maxConcurrent} required /><small>Aggregate overlap cap, from 1 to 100.</small></div>{/if}
        </div>
        <p class="schedule-warning">{editingSchedule ? 'Review the new cursor and policy values before saving. Existing occurrence identities are preserved.' : 'Creation enables the schedule immediately. Review the start time and policies before submitting.'}</p>
      </section>
      <div class="schedule-actions">{#if editingSchedule}<button type="button" class="button quiet" onclick={cancelEditSchedule} disabled={saving}>Cancel</button>{:else}<button type="button" class="button quiet" onclick={() => navigate('/schedules')}>Cancel</button>{/if}<button type="submit" class="button primary" disabled={saving || !publishedVersions.length}>{saving ? (editingSchedule ? 'Saving…' : 'Creating…') : editingSchedule ? 'Save schedule' : 'Create schedule'}</button></div>
    </form>
  {:else if selectedSchedule}
    <div class="schedule-detail-top"><div><p class="record-id mono">{selectedSchedule.id}</p><p class="schedule-detail-subtitle">Pinned workflow version <span class="mono">{selectedSchedule.workflow_version_id}</span></p></div><div class="schedule-actions inline-actions"><span class="state-text" class:success={selectedSchedule.enabled} class:muted={!selectedSchedule.enabled}><span class="state-dot"></span>{selectedSchedule.enabled ? 'Enabled' : 'Paused'}</span>{#if canOperate}<button class="button quiet" disabled={saving} onclick={() => void beginEditSchedule(selectedSchedule!)}>Edit schedule</button><button class="button quiet" disabled={saving} onclick={() => toggleEnabled(selectedSchedule!)}>{saving ? 'Updating…' : selectedSchedule.enabled ? 'Pause schedule' : 'Enable schedule'}</button>{/if}<button class="button quiet" onclick={() => navigate('/schedules')}>All schedules</button></div></div>
    <section class="schedule-summary">
      <div><span class="eyebrow">Trigger</span><strong>{selectedSchedule.kind === 'cron' ? 'Cron' : selectedSchedule.kind === 'interval' ? 'Fixed interval' : 'One-time'}</strong><span class="mono">{schedulePattern(selectedSchedule)}</span></div>
      <div><span class="eyebrow">Timezone</span><strong>{selectedSchedule.timezone}</strong><span>Start {dateInTimezone(selectedSchedule.starts_at, selectedSchedule.timezone)}</span></div>
      <div><span class="eyebrow">Next occurrence</span><strong>{dateInTimezone(selectedSchedule.next_run_at, selectedSchedule.timezone)}</strong><span>{selectedSchedule.next_run_at ? 'Occurrence cursor' : 'No future occurrence'}</span></div>
      <div><span class="eyebrow">Calendar exceptions</span><strong>{selectedSchedule.excluded_dates?.length ?? 0}</strong><span>{selectedSchedule.excluded_dates?.length ? 'Excluded local dates' : 'None configured'}</span></div>
    </section>
    <section class="schedule-panel calendar-exclusions-panel" aria-labelledby="calendar-exclusions-title">
      <div class="schedule-panel-heading"><div><h2 id="calendar-exclusions-title">Calendar exceptions</h2><p>Occurrences on these local dates are recorded as skipped using the schedule timezone. Changes affect future occurrences only.</p></div></div>
      {#if selectedSchedule.excluded_dates?.length}
        <ul class="calendar-date-list">{#each selectedSchedule.excluded_dates as date (date)}<li><time datetime={date}>{date}</time></li>{/each}</ul>
      {:else}<p class="backfill-empty">No dates are excluded.</p>{/if}
    </section>
    <section class="schedule-panel"><div class="schedule-panel-heading"><div><h2>Workflow inputs</h2><p>These non-secret values are pinned to every scheduled occurrence.</p></div></div><pre class="schedule-input-snapshot">{JSON.stringify(selectedSchedule.inputs ?? {}, null, 2)}</pre></section>
    <section class="schedule-panel schedule-policy-detail"><div class="schedule-panel-heading"><div><h2>Execution policy</h2><p>These policies determine how delayed and overlapping occurrences are handled.</p></div></div>
      <div class="schedule-policy-grid"><div><span class="eyebrow">Misfire</span><strong>{selectedSchedule.misfire_policy === 'catch_up' ? 'Catch up' : 'Skip'}</strong><span>{selectedSchedule.misfire_grace_seconds}s grace · {selectedSchedule.catchup_limit} catch-up limit</span></div><div><span class="eyebrow">Overlap</span><strong>{selectedSchedule.overlap_policy === 'forbid' ? 'Forbid' : 'Allow bounded overlap'}</strong><span>{selectedSchedule.overlap_policy === 'forbid' ? 'Maximum 1 active occurrence' : `${selectedSchedule.max_concurrent} active occurrences maximum`}</span></div></div>
    </section>
    <section class="schedule-panel revision-panel"><div class="schedule-panel-heading"><div><h2>Configuration history</h2><p>Saved changes record the actor and a non-secret configuration snapshot.</p></div><span class="eyebrow">{revisions.length} revisions</span></div>
      {#if revisionError}<p class="preview-error" role="alert">Could not load revision history: {revisionError}</p>
      {:else if !revisions.length}<p class="revision-empty">No revision history is available yet.</p>
      {:else}<ol class="revision-list">{#each revisions as revision (revision.revision)}<li><div class="revision-heading"><strong>Revision {revision.revision}</strong><time datetime={revision.created_at}>Saved {dateInTimezone(revision.created_at, selectedSchedule.timezone)}</time></div><p>Changed by <span class="mono revision-actor" title={revision.actor_id ?? 'System migration'}>{revision.actor_id ?? 'System (migration)'}</span></p><details><summary>View saved configuration</summary><pre class="schedule-input-snapshot">{JSON.stringify(revision.config, null, 2)}</pre></details></li>{/each}</ol>{/if}
    </section>
    {#if canOperate}<section class="schedule-panel backfill-panel"><div class="schedule-panel-heading"><div><h2>Historical backfill</h2><p>Materialize nominal occurrences for an explicit past range. This does not move the live schedule cursor.</p></div></div><div class="schedule-grid"><div class="schedule-field"><label for="backfill-from">Start · your local time (inclusive)</label><input id="backfill-from" class="text-input" type="datetime-local" bind:value={backfillFromLocal} required /></div><div class="schedule-field"><label for="backfill-through">End · your local time (exclusive)</label><input id="backfill-through" class="text-input" type="datetime-local" bind:value={backfillThroughLocal} required /></div></div><p class="backfill-note">Range is [start, end), up to 31 days and 100 nominal occurrences per request. Calendar-excluded dates are recorded separately from overlap skips; existing occurrence identities are skipped.</p><div class="backfill-actions"><button class="button quiet" onclick={loadBackfillPreview} disabled={backfillPending || saving || backfillPreviewLoading}>{backfillPreviewLoading ? 'Calculating…' : 'Preview range'}</button><button class="button primary" onclick={askBackfill} disabled={backfillPending || saving || backfillPreviewLoading || !backfillPreview || backfillPreviewKey !== backfillInputKey || backfillPreview.overLimit}>{backfillPreview?.overLimit ? 'Narrow range to continue' : 'Review backfill'}</button></div>{#if backfillError}<p class="preview-error" role="alert">{backfillError}</p>{/if}{#if backfillPreviewError}<p class="preview-error" role="alert">{backfillPreviewError}</p>{/if}{#if backfillPreview && backfillPreviewKey === backfillInputKey}<section class="backfill-preview" aria-labelledby="backfill-preview-title" aria-live="polite"><div class="backfill-preview-heading"><h3 id="backfill-preview-title">Nominal occurrence preview</h3><span>{backfillPreview.overLimit ? 'More than 100' : backfillPreview.items.length} {backfillPreview.items.length === 1 ? 'occurrence' : 'occurrences'}</span></div><p>All listed times are inside the selected half-open range. Excluded dates use the schedule timezone. Existing occurrence IDs and overlap limits are checked transactionally at submission; available capacity can still affect execution.</p>{#if backfillPreview.overLimit}<p class="preview-error">This range exceeds the 100-occurrence limit. Narrow it and preview again.</p>{/if}{#if !backfillPreview.items.length}<p class="backfill-empty">No nominal occurrences fall within this range.</p>{:else}<ol class="backfill-occurrence-list">{#each backfillPreview.items as item, index (`${item.occurrence_at}-${index}`)}<li class:excluded={item.excluded}><span><span>Occurrence {index + 1}</span><small class="preview-outcome">{previewOutcome(item)}</small></span><time datetime={item.occurrence_at}>{dateInTimezone(item.occurrence_at, selectedSchedule.timezone)}</time></li>{/each}</ol>{/if}</section>{/if}</section>{/if}
    <section class="schedule-panel occurrence-panel"><div class="schedule-panel-heading"><div><h2>Occurrences</h2><p>Recent scheduled times and their materialized outcome.</p></div><span class="eyebrow">{occurrences.length} records</span></div>
      {#if !occurrences.length}<div class="schedule-empty compact-empty"><h2>No occurrences recorded</h2><p>The Core schedule loop records an occurrence when its scheduled time is due.</p></div>
      {:else}<div class="occurrence-list">{#each occurrences as occurrence (occurrence.id)}<article class="occurrence-row"><div><strong>{dateInTimezone(occurrence.occurrence_at, selectedSchedule.timezone)}</strong><span class="mono occurrence-id">{occurrence.id}</span></div><span class="state-text" class:success={occurrence.state === 'queued'} class:danger={occurrence.state === 'failed'}><span class="state-dot"></span>{occurrence.state}</span>{#if occurrence.reason}<p class="occurrence-reason">{occurrenceReason(occurrence.reason)}</p>{/if}{#if occurrence.workflow_run_id}<a class="occurrence-run mono" href={'/workflow-runs/' + occurrence.workflow_run_id} onclick={(event) => { event.preventDefault(); navigate('/workflow-runs/' + encodeURIComponent(occurrence.workflow_run_id!)); }}>Workflow run {occurrence.workflow_run_id}</a>{/if}</article>{/each}</div>{/if}
    </section>
  {:else}
    <section class="schedule-empty"><h2>Schedule not found</h2><p>This schedule is no longer in the current list, or the API did not return it.</p><button class="button quiet" onclick={() => navigate('/schedules')}>Return to schedules</button></section>
  {/if}
</section>

<ConfirmDialog
  open={backfillConfirmation !== null}
  title="Backfill this schedule range?"
  description="Intervalis will create durable occurrence records and workflow runs for each of the nominal times shown in the preview. The operation is bounded and repeated requests are idempotent."
  resource={selectedSchedule?.name ?? ''}
  consequence={backfillConfirmation ? `${backfillConfirmation.items.length} nominal ${backfillConfirmation.items.length === 1 ? 'occurrence' : 'occurrences'}; ${calendarExcludedCount(backfillConfirmation.items)} will be skipped by calendar exceptions. From ${backfillConfirmation.from.toLocaleString()} inclusive to ${backfillConfirmation.through.toLocaleString()} exclusive. Existing occurrence identities and overlap limits are checked transactionally; the preview does not predict runner capacity.` : ''}
  confirmLabel="Create backfill runs"
  pending={backfillPending}
  error={backfillError}
  oncancel={() => { if (!backfillPending) backfillConfirmation = null; }}
  onconfirm={() => void confirmBackfill()}
/>

<style>
  .schedule-center { width: 100%; min-width: 0; }
  .schedule-center .page-heading { margin-bottom: 22px; }
  .schedule-form { display: grid; max-width: 1120px; gap: 14px; }
  .schedule-input-snapshot { margin: 0; max-width: 100%; overflow: auto; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--canvas); padding: 12px; color: var(--ink); font: 12px/1.55 var(--font-mono); white-space: pre-wrap; overflow-wrap: anywhere; }
  .schedule-panel { min-width: 0; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 17px; }
  .schedule-panel-heading { display: flex; align-items: flex-start; justify-content: space-between; gap: 14px; margin-bottom: 17px; }
  .schedule-panel-heading h2 { margin: 0; font-size: 14px; font-weight: 600; }
  .schedule-panel-heading p { margin: 4px 0 0; color: var(--muted); font-size: 11px; line-height: 1.5; }
  .preview-panel .schedule-panel-heading { align-items: center; }
  .preview-list { display: grid; gap: 0; margin: 0; padding: 0; list-style: none; }
  .preview-list li { display: flex; min-width: 0; justify-content: space-between; gap: 12px; border-top: 1px solid var(--line); padding: 9px 0; font-size: 12px; }
  .preview-list li > span { display: grid; min-width: 0; gap: 3px; color: var(--muted); }
  .preview-outcome { color: var(--muted); font-size: 10px; }
  .preview-list li.excluded .preview-outcome, .backfill-occurrence-list li.excluded .preview-outcome { color: var(--warning); }
  .preview-list time { text-align: right; }
  .preview-error { margin: 0; color: var(--danger); font-size: 12px; }
  .schedule-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 15px 17px; }
  .schedule-field { display: grid; min-width: 0; align-content: start; gap: 7px; }
  .schedule-field.full { grid-column: 1 / -1; }
  .schedule-field > label { color: var(--ink); font-size: 12px; font-weight: 500; }
  .schedule-field small { color: var(--muted); font-size: 11px; line-height: 1.45; }
  .schedule-field small a { color: var(--accent); }
  .excluded-dates-editor { min-height: 92px; resize: vertical; font: 12px/1.5 var(--font-mono); }
  .schedule-select-wrap { position: relative; min-width: 0; }
  .schedule-select-wrap .select-control { appearance: none; padding-right: 36px; }
  .schedule-select-wrap :global(.select-indicator) { position: absolute; top: 50%; right: 12px; pointer-events: none; color: var(--muted); transform: translateY(-50%); }
  .number-suffix { position: relative; }
  .number-suffix input { padding-right: 72px; }
  .number-suffix span { position: absolute; inset: 0 10px 0 auto; display: flex; align-items: center; color: var(--muted); font-size: 11px; pointer-events: none; }
  .schedule-warning, .schedule-policy-note { border-left: 2px solid var(--warning); margin: 17px 0 0; padding: 8px 11px; color: var(--muted); font-size: 11px; line-height: 1.5; }
  .schedule-actions { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 8px; }
  .schedule-empty { display: grid; justify-items: start; gap: 10px; max-width: 650px; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 22px; }
  .schedule-empty h2 { margin: 0; font-size: 15px; }
  .schedule-empty p { margin: 0 0 3px; color: var(--muted); line-height: 1.5; }
  .schedule-empty.compact-empty { max-width: none; border-style: dashed; padding: 17px; }
  .schedule-list { display: grid; gap: 8px; }
  .schedule-row { display: grid; grid-template-columns: minmax(160px, 1.2fr) minmax(150px, 1fr) minmax(170px, 1fr) auto; align-items: center; gap: 14px; min-width: 0; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 14px; }
  .schedule-row-main, .schedule-cell { display: grid; min-width: 0; gap: 5px; }
  .schedule-name { width: fit-content; color: var(--accent); font-size: 13px; font-weight: 600; text-decoration: none; }
  .schedule-name:hover { text-decoration: underline; text-underline-offset: 3px; }
  .schedule-pattern { overflow-wrap: anywhere; color: var(--muted); font-size: 11px; }
  .schedule-label { color: var(--muted); font-size: 10px; }
  .schedule-id { overflow: hidden; color: var(--muted); font-size: 10px; text-overflow: ellipsis; }
  .schedule-status { display: flex; align-items: center; justify-content: flex-end; gap: 10px; }
  .schedule-status .state-text { font-size: 11px; }
  .schedule-alert { display: flex; align-items: center; justify-content: space-between; gap: 14px; margin-bottom: 14px; border: 1px solid var(--line); border-left: 3px solid var(--accent); border-radius: var(--control-radius); background: var(--surface); padding: 12px 14px; }
  .schedule-alert p { margin: 5px 0 0; color: var(--muted); line-height: 1.45; }
  .schedule-alert.error { border-left-color: var(--danger); }
  .schedule-alert.success { border-left-color: var(--success); color: var(--success); }
  .schedule-detail-top { display: flex; align-items: center; justify-content: space-between; gap: 18px; margin-bottom: 15px; }
  .schedule-detail-top .record-id { margin: 0; }
  .schedule-detail-subtitle { margin: 5px 0 0; color: var(--muted); line-height: 1.45; }
  .inline-actions { align-items: center; }
  .schedule-summary { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px; margin-bottom: 14px; }
  .schedule-summary > div, .schedule-policy-grid > div { display: grid; min-width: 0; align-content: start; gap: 7px; border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--surface); padding: 14px; }
  .schedule-summary strong, .schedule-policy-grid strong { overflow-wrap: anywhere; font-size: 12px; font-weight: 600; }
  .schedule-summary > div > span:last-child, .schedule-policy-grid > div > span:last-child { overflow-wrap: anywhere; color: var(--muted); font-size: 11px; }
  .schedule-policy-detail { margin-bottom: 14px; }
  .revision-panel { margin-bottom: 14px; }
  .revision-empty { margin: 0; color: var(--muted); font-size: 12px; }
  .revision-list { display: grid; gap: 10px; margin: 0; padding: 0; list-style: none; }
  .revision-list > li { display: grid; min-width: 0; gap: 8px; border: 1px solid var(--line); border-radius: var(--control-radius); background: color-mix(in srgb, var(--ink) 1.5%, var(--surface)); padding: 12px; }
  .revision-heading { display: flex; justify-content: space-between; align-items: baseline; gap: 10px; font-size: 12px; }
  .revision-heading time, .revision-list p { color: var(--muted); font-size: 11px; }
  .revision-list p { min-width: 0; margin: 0; }
  .revision-actor { overflow-wrap: anywhere; }
  .revision-list details { min-width: 0; }
  .revision-list summary { width: fit-content; color: var(--accent); cursor: pointer; font-size: 11px; }
  .revision-list pre { margin-top: 8px; }
  .schedule-policy-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
  .calendar-exclusions-panel { margin-bottom: 14px; }
  .calendar-date-list { display: flex; flex-wrap: wrap; gap: 7px; margin: 0; padding: 0; list-style: none; }
  .calendar-date-list li { border: 1px solid var(--line); border-radius: var(--control-radius); background: var(--canvas); padding: 6px 9px; font: 11px/1.4 var(--font-mono); }
  .backfill-occurrence-list li > span { display: grid; min-width: 0; gap: 2px; }
  .schedule-policy-grid .eyebrow { margin: 0; }
  .backfill-panel { display: grid; justify-items: start; gap: 12px; }
  .backfill-panel .schedule-panel-heading { width: 100%; margin-bottom: 0; }
  .backfill-panel .schedule-grid { width: 100%; }
  .backfill-note { margin: 0; max-width: 760px; color: var(--muted); font-size: 11px; line-height: 1.5; }
  .backfill-actions { display: flex; flex-wrap: wrap; gap: 8px; }
  .backfill-preview { display: grid; width: 100%; min-width: 0; gap: 10px; border: 1px solid var(--line); border-radius: var(--control-radius); background: color-mix(in srgb, var(--ink) 1.5%, var(--surface)); padding: 13px; }
  .backfill-preview-heading { display: flex; align-items: baseline; justify-content: space-between; gap: 12px; }
  .backfill-preview-heading h3 { margin: 0; font-size: 12px; font-weight: 600; }
  .backfill-preview-heading span { color: var(--muted); font-size: 11px; }
  .backfill-preview > p { margin: 0; color: var(--muted); font-size: 11px; line-height: 1.5; }
  .backfill-preview > p.preview-error { color: var(--danger); }
  .backfill-empty { padding: 8px 0; }
  .backfill-occurrence-list { display: grid; max-height: 260px; gap: 0; overflow: auto; margin: 0; padding: 0; list-style: none; }
  .backfill-occurrence-list li { display: flex; min-width: 0; justify-content: space-between; gap: 12px; border-top: 1px solid var(--line); padding: 8px 0; font-size: 11px; }
  .backfill-occurrence-list li span { color: var(--muted); }
  .backfill-occurrence-list time { text-align: right; }
  .occurrence-panel { margin-bottom: 18px; }
  .occurrence-list { display: grid; gap: 8px; }
  .occurrence-row { display: grid; grid-template-columns: minmax(0, 1fr) auto; gap: 7px 15px; border: 1px solid var(--line); border-radius: var(--control-radius); background: color-mix(in srgb, var(--ink) 1.5%, var(--surface)); padding: 12px; }
  .occurrence-row > div { display: grid; min-width: 0; gap: 4px; }
  .occurrence-row strong { font-size: 12px; }
  .occurrence-id { overflow-wrap: anywhere; color: var(--muted); font-size: 10px; }
  .occurrence-row .state-text { align-self: start; font-size: 11px; }
  .occurrence-reason { grid-column: 1 / -1; margin: 0; color: var(--muted); font-size: 11px; }
  .occurrence-run { grid-column: 1 / -1; width: fit-content; color: var(--accent); font-size: 10px; overflow-wrap: anywhere; }
  @media (max-width: 900px) {
    .schedule-row { grid-template-columns: minmax(150px, 1.1fr) minmax(140px, 1fr) minmax(145px, 1fr); }
    .schedule-summary { grid-template-columns: repeat(2, minmax(0, 1fr)); }
    .schedule-status { grid-column: 1 / -1; justify-content: flex-start; border-top: 1px solid var(--line); padding-top: 10px; }
  }
  @media (max-width: 760px) {
    .schedule-grid { grid-template-columns: minmax(0, 1fr); }
    .schedule-field.full { grid-column: 1; }
    .schedule-detail-top { align-items: flex-start; flex-direction: column; }
    .schedule-detail-top .schedule-actions { width: 100%; justify-content: flex-start; }
  }
  @media (max-width: 560px) {
    .schedule-center .page-heading { gap: 12px; }
    .schedule-center .page-heading > .button { width: 100%; }
    .schedule-panel { padding: 13px; }
    .preview-panel .schedule-panel-heading { align-items: flex-start; flex-direction: column; }
    .schedule-actions { width: 100%; }
    .schedule-actions .button { min-height: 44px; flex: 1; }
    .schedule-row { grid-template-columns: minmax(0, 1fr); gap: 10px; padding: 12px; }
    .schedule-status { grid-column: 1; justify-content: space-between; }
    .schedule-summary, .schedule-policy-grid { grid-template-columns: minmax(0, 1fr); }
    .schedule-alert { align-items: flex-start; flex-wrap: wrap; }
    .schedule-alert .button { margin-left: auto; }
    .occurrence-row { grid-template-columns: minmax(0, 1fr) auto; }
  }
</style>
