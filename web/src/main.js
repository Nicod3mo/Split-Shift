import '@xterm/xterm/css/xterm.css';
import './style.css';
import { createTerminal } from './terminal.js';
import { ApiError, createReplayClient } from './api.js';

// Documents (fixtures or replays) the server accepts.
const MAX_DOCUMENT_BYTES = 256 * 1024;
const BUSY_DELAY_MS = 250;

const $ = (id) => document.getElementById(id);
const ui = {
  step: $('step'),
  kind: $('kind'),
  connection: $('connection'),
  connectionChip: $('connection').closest('.chip'),
  resolution: $('resolution'),
  resolutionChip: $('resolution').closest('.chip'),
  first: $('first'),
  prev: $('prev'),
  next: $('next'),
  last: $('last'),
  scrub: $('scrub'),
  resolveA: $('resolve-a'),
  resolveB: $('resolve-b'),
  clearResolution: $('clear-resolution'),
  loadFile: $('load-file'),
  exportButton: $('export'),
  reset: $('reset'),
  viewToggle: $('view-toggle'),
  error: $('error'),
  errorTitle: $('error-title'),
  errorDetail: $('error-detail'),
  errorRetry: $('error-retry'),
  errorDismiss: $('error-dismiss'),
  workspace: $('workspace'),
  conflicts: $('conflicts'),
  conflictsEmpty: $('conflicts-empty'),
  finalTextBody: $('final-text-body'),
  help: $('help'),
};

const CONNECTION_LABELS = {
  connected: 'Connected',
  offline: 'Offline',
  syncing: 'Syncing',
  converged: 'Converged',
};

const ERROR_TITLES = {
  network: 'Cannot reach the Split Shift server.',
  invalid_json: 'That file is not valid JSON.',
  invalid_fixture: 'That file is not a valid Split Shift fixture.',
  invalid_replay: 'That replay file is not valid.',
  replay_mismatch: 'That replay does not match its recorded changes; it was edited or is damaged.',
  no_conflict: 'There is no conflict to resolve in this replay.',
  too_large: 'That file is too large (the limit is 256 KiB).',
  invalid_action: 'The server did not accept that action.',
  invalid_request: 'The server did not accept that request.',
  unknown_session: 'This replay session has expired.',
  timeout: 'The replay took too long to compute.',
  engine_unavailable: 'The replay engine is not available on the server.',
  internal: 'The server had a problem. Try again in a moment.',
};

// ---------------------------------------------------------------- terminal

const terminal = createTerminal($('terminal'), {
  onResize: () => client.resize(),
});

// ------------------------------------------------------------------ errors

let retryAction = null;

function showError(title, detail = '', retry = null) {
  ui.errorTitle.textContent = title;
  ui.errorDetail.textContent = detail;
  retryAction = retry;
  ui.errorRetry.hidden = !retry;
  ui.error.hidden = false;
}

function clearError() {
  ui.error.hidden = true;
  ui.errorTitle.textContent = '';
  ui.errorDetail.textContent = '';
  retryAction = null;
}

// error is an ApiError (failed request) or the `error` object of a render.
function describeError(error) {
  const code = typeof error?.code === 'string' ? error.code : '';
  let detail = error instanceof ApiError ? error.detail : typeof error?.message === 'string' ? error.message : '';
  const status = Number(error?.status) || 0;
  if (!detail && status) detail = `HTTP ${status}`;
  if (ERROR_TITLES[code]) return { title: ERROR_TITLES[code], detail };
  if (status >= 500) return { title: ERROR_TITLES.internal, detail };
  return { title: 'Something went wrong.', detail: detail || code };
}

ui.errorDismiss.addEventListener('click', clearError);
ui.errorRetry.addEventListener('click', () => {
  const retry = retryAction;
  clearError();
  if (retry) retry();
});

// ------------------------------------------------------------------ render

let scrubbing = false;
let latest = null;

function toInt(value, fallback) {
  return Number.isInteger(value) ? value : fallback;
}

function setDisabled(button, disabled) {
  button.setAttribute('aria-disabled', String(disabled));
}

function formatValue(value) {
  if (typeof value === 'string') return value;
  if (value === null || value === undefined) return 'null';
  if (typeof value === 'object') return JSON.stringify(value);
  return String(value);
}

function syncScrub() {
  if (!latest || scrubbing) return;
  const count = Math.max(toInt(latest.count, 0), 0);
  const lastIndex = Math.max(count - 1, 0);
  const index = Math.min(Math.max(toInt(latest.index, 0), 0), lastIndex);
  ui.scrub.max = String(lastIndex);
  ui.scrub.value = String(index);
  ui.scrub.disabled = count <= 1;
  const kind = typeof latest.kind === 'string' && latest.kind ? `, ${latest.kind}` : '';
  ui.scrub.setAttribute('aria-valuetext', `Step ${index} of ${lastIndex}${kind}`);
}

function renderConflicts(list) {
  const conflicts = Array.isArray(list) ? list.filter((c) => c && typeof c === 'object') : [];
  const items = conflicts.map((conflict) => {
    const item = document.createElement('li');
    const key = document.createElement('span');
    key.className = 'conflict-key';
    key.textContent = formatValue(conflict.key);
    const values = document.createElement('ul');
    values.className = 'conflict-values';
    for (const entry of Array.isArray(conflict.values) ? conflict.values : []) {
      const value = document.createElement('li');
      value.className = 'conflict-value';
      const device = document.createElement('span');
      const name = entry && typeof entry.device === 'string' ? entry.device : '?';
      device.className = `device device-${name === 'A' || name === 'B' ? name : 'other'}`;
      const hidden = document.createElement('span');
      hidden.className = 'visually-hidden';
      hidden.textContent = 'Device ';
      device.append(hidden, name);
      const text = document.createElement('span');
      text.textContent = formatValue(entry ? entry.value : null);
      value.append(device, text);
      values.append(value);
    }
    item.append(key, values);
    return item;
  });
  ui.conflicts.replaceChildren(...items);
  ui.conflicts.hidden = items.length === 0;
  ui.conflictsEmpty.hidden = items.length > 0;
}

// Same rule as the native TUI: splitshift-replay-<work order id>.json, with
// characters that are unsafe in file names replaced by "-".
function exportFileName(workOrderId) {
  let id = '';
  for (const ch of formatValue(workOrderId ?? '')) {
    id += /^[A-Za-z0-9._-]$/.test(ch) ? ch : '-';
    if (id.length >= 64) break;
  }
  id = id.replace(/^[.-]+|[.-]+$/g, '');
  return `splitshift-replay-${id || 'replay'}.json`;
}

function downloadReplay(replay) {
  const name = exportFileName(replay?.fixture?.work_order?.id);
  const blob = new Blob([`${JSON.stringify(replay, null, 2)}\n`], { type: 'application/json' });
  const url = URL.createObjectURL(blob);
  const link = document.createElement('a');
  link.href = url;
  link.download = name;
  link.hidden = true;
  document.body.append(link);
  link.click();
  link.remove();
  setTimeout(() => URL.revokeObjectURL(url), 30_000);
}

function render(data, action) {
  latest = data;
  terminal.render(data.frame);

  const count = Math.max(toInt(data.count, 0), 0);
  const lastIndex = Math.max(count - 1, 0);
  const index = Math.min(Math.max(toInt(data.index, 0), 0), lastIndex);
  ui.step.textContent = count > 0 ? `Step ${index} / ${lastIndex}` : 'Step – / –';
  ui.kind.textContent = typeof data.kind === 'string' ? data.kind : '';

  const connection = typeof data.connection === 'string' ? data.connection : 'unknown';
  ui.connection.textContent = CONNECTION_LABELS[connection] || connection;
  ui.connectionChip.dataset.state = connection;

  const choice = data.resolution === 'A' || data.resolution === 'B' ? data.resolution : null;
  ui.resolution.textContent = choice ? `Resolved with ${choice}` : 'No resolution';
  ui.resolutionChip.dataset.choice = choice || '';
  ui.resolveA.setAttribute('aria-pressed', String(choice === 'A'));
  ui.resolveB.setAttribute('aria-pressed', String(choice === 'B'));
  setDisabled(ui.clearResolution, !choice);

  setDisabled(ui.first, index <= 0);
  setDisabled(ui.prev, index <= 0);
  setDisabled(ui.next, index >= lastIndex);
  setDisabled(ui.last, index >= lastIndex);
  syncScrub();

  const textView = client.view === 'text';
  ui.viewToggle.setAttribute('aria-pressed', String(textView));

  renderConflicts(data.conflicts);

  const text = typeof data.text === 'string' ? data.text : '';
  if (ui.finalTextBody.textContent !== text) ui.finalTextBody.textContent = text;

  if (data.error && typeof data.error === 'object') {
    const { title, detail } = describeError(data.error);
    showError(title, detail);
  } else if (action && action.type !== 'resize') {
    clearError();
  }

  if (action && action.type === 'export' && !data.error) {
    if (data.replay && typeof data.replay === 'object') downloadReplay(data.replay);
    else showError('The server did not return a replay to export.');
  }

  ui.workspace.setAttribute('aria-busy', 'false');
}

// ------------------------------------------------------------------ client

let busyTimer = 0;

const client = createReplayClient({
  getSize: () => terminal.size(),
  onRender: render,
  onError: (error, retry) => {
    const { title, detail } = describeError(error);
    showError(title, detail, error.retryable ? retry : null);
    ui.workspace.setAttribute('aria-busy', 'false');
  },
  onBusy: (busy) => {
    clearTimeout(busyTimer);
    if (busy) busyTimer = setTimeout(() => ui.workspace.classList.add('is-busy'), BUSY_DELAY_MS);
    else ui.workspace.classList.remove('is-busy');
  },
});

// ---------------------------------------------------------------- controls

function onClick(button, handler) {
  button.addEventListener('click', (event) => {
    if (button.getAttribute('aria-disabled') === 'true') {
      event.preventDefault();
      return;
    }
    handler();
  });
}

onClick(ui.first, () => client.act({ type: 'first' }));
onClick(ui.prev, () => client.act({ type: 'prev' }));
onClick(ui.next, () => client.act({ type: 'next' }));
onClick(ui.last, () => client.act({ type: 'last' }));
onClick(ui.resolveA, () => client.act({ type: 'resolve', choose: 'A' }));
onClick(ui.resolveB, () => client.act({ type: 'resolve', choose: 'B' }));
onClick(ui.clearResolution, () => client.act({ type: 'clear_resolution' }));
onClick(ui.exportButton, () => client.act({ type: 'export' }));
onClick(ui.reset, () => client.act({ type: 'reset' }));
onClick(ui.viewToggle, () => client.toggleView());

ui.scrub.addEventListener('pointerdown', () => {
  scrubbing = true;
});
window.addEventListener('pointerup', () => {
  if (!scrubbing) return;
  scrubbing = false;
  syncScrub();
});
ui.scrub.addEventListener('input', () => client.seek(Number(ui.scrub.value)));
ui.scrub.addEventListener('change', () => {
  scrubbing = false;
  client.seek(Number(ui.scrub.value));
});

ui.loadFile.addEventListener('change', async () => {
  const file = ui.loadFile.files && ui.loadFile.files[0];
  if (!file) return;
  try {
    if (file.size > MAX_DOCUMENT_BYTES) {
      showError(ERROR_TITLES.too_large, `${file.name} is ${Math.ceil(file.size / 1024)} KiB.`);
      return;
    }
    let text;
    try {
      text = (await file.text()).replace(/^\uFEFF/, '').trim();
    } catch {
      showError('That file could not be read.', file.name);
      return;
    }
    let parsed;
    try {
      parsed = JSON.parse(text);
    } catch (err) {
      showError(ERROR_TITLES.invalid_json, `${file.name}: ${err.message}`);
      return;
    }
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
      showError('That file is not a Split Shift fixture or replay.', 'Expected a JSON object.');
      return;
    }
    client.load(text);
  } finally {
    ui.loadFile.value = '';
  }
});

// ---------------------------------------------------------------- keyboard

function toggleHelp() {
  ui.help.open = !ui.help.open;
  if (ui.help.open) ui.help.querySelector('summary').focus();
}

const KEYS = {
  ArrowLeft: () => client.act({ type: 'prev' }),
  h: () => client.act({ type: 'prev' }),
  ArrowRight: () => client.act({ type: 'next' }),
  l: () => client.act({ type: 'next' }),
  Home: () => client.act({ type: 'first' }),
  g: () => client.act({ type: 'first' }),
  End: () => client.act({ type: 'last' }),
  G: () => client.act({ type: 'last' }),
  '[': () => client.jump(-5),
  ']': () => client.jump(5),
  a: () => client.act({ type: 'resolve', choose: 'A' }),
  b: () => client.act({ type: 'resolve', choose: 'B' }),
  x: () => client.act({ type: 'clear_resolution' }),
  t: () => client.toggleView(),
  e: () => client.act({ type: 'export' }),
  '?': toggleHelp,
  // Like the terminal's esc: close what is open, else leave the text view.
  Escape: () => {
    if (!ui.error.hidden) clearError();
    else if (ui.help.open) ui.help.open = false;
    else if (client.view === 'text') client.toggleView();
  },
};
for (const key of ['a', 'b', 'x', 't', 'e']) KEYS[key.toUpperCase()] = KEYS[key];

// Keys the scrub slider handles natively.
const RANGE_KEYS = new Set(['ArrowLeft', 'ArrowRight', 'ArrowUp', 'ArrowDown', 'Home', 'End', 'PageUp', 'PageDown']);

function ownsKey(target, key) {
  if (!(target instanceof HTMLElement)) return false;
  if (target.isContentEditable) return true;
  if (target.classList.contains('xterm-helper-textarea')) return false;
  if (target.tagName === 'TEXTAREA' || target.tagName === 'SELECT') return true;
  if (target.tagName === 'INPUT') {
    if (target.type === 'range') return RANGE_KEYS.has(key);
    return target.type !== 'file' && target.type !== 'button' && target.type !== 'checkbox';
  }
  return false;
}

document.addEventListener('keydown', (event) => {
  if (event.defaultPrevented || event.ctrlKey || event.metaKey || event.altKey || event.isComposing) return;
  const handler = KEYS[event.key];
  if (!handler || ownsKey(event.target, event.key)) return;
  event.preventDefault();
  handler();
});

// ------------------------------------------------------------------- start

terminal.initialSize();
client.start();
