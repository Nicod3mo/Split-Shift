// Client for the Split Shift web adapter. Each browser tab owns one replay
// session on the server; its id lives in sessionStorage so a reload keeps the
// replay while a second tab gets its own. Actions are sent one at a time, in
// order, using only the adapter's closed action set.

const STORAGE_KEY = 'splitshift.tab.v1';
const CHANNEL_NAME = 'splitshift.tabs';
const SESSION_ID = /^[A-Za-z0-9_-]{8,128}$/;
const PROBE_MS = 150;
const MAX_QUEUE = 24;

export class ApiError extends Error {
  constructor(code, message = '', status = 0) {
    super(message || code);
    this.name = 'ApiError';
    this.code = code;
    this.detail = message;
    this.status = status;
  }

  get retryable() {
    return this.code === 'network' || this.status >= 500;
  }
}

function randomId() {
  const bytes = new Uint8Array(8);
  crypto.getRandomValues(bytes);
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
}

function readStored() {
  try {
    const value = JSON.parse(sessionStorage.getItem(STORAGE_KEY) || 'null');
    if (value && typeof value.session === 'string' && SESSION_ID.test(value.session)) {
      return { session: value.session, view: value.view === 'text' ? 'text' : 'lanes' };
    }
  } catch {
    // Storage disabled or corrupt: start a fresh replay.
  }
  return null;
}

function writeStored(value) {
  try {
    sessionStorage.setItem(STORAGE_KEY, JSON.stringify(value));
  } catch {
    // Without storage the replay still works; it just does not survive a reload.
  }
}

function isRender(data) {
  return Boolean(data) && typeof data === 'object' && typeof data.frame === 'string';
}

function errorFrom(status, data) {
  const err = data && typeof data === 'object' && data.error && typeof data.error === 'object' ? data.error : null;
  let code = err && typeof err.code === 'string' ? err.code : '';
  if (!code) code = status === 404 ? 'unknown_session' : status === 413 ? 'too_large' : `http_${status}`;
  const message = err && typeof err.message === 'string' ? err.message : '';
  return new ApiError(code, message, status);
}

async function post(url, body) {
  let response;
  try {
    response = await fetch(url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
      body,
      cache: 'no-store',
      credentials: 'same-origin',
    });
  } catch {
    throw new ApiError('network', 'Check that the server is running and your connection is up, then retry.');
  }
  let data = null;
  try {
    data = await response.json();
  } catch {
    data = null;
  }
  return { status: response.status, data };
}

function serialize(action) {
  if (action.type === 'load') {
    // The file text was validated with JSON.parse; splicing it in verbatim
    // keeps every number exactly as written (no float round trip).
    return `{"type":"load","document":${action.documentText}}`;
  }
  return JSON.stringify(action);
}

function clampIndex(index, count) {
  const max = Number.isFinite(count) && count > 0 ? count - 1 : 0;
  const value = Number.isFinite(index) ? Math.round(index) : 0;
  return Math.min(Math.max(value, 0), max);
}

export function createReplayClient({ getSize, onRender, onError, onBusy }) {
  const tab = randomId();
  const stored = readStored();
  let session = null;
  let candidate = stored ? stored.session : null;
  let view = stored ? stored.view : 'lanes';
  let last = null;
  let serverSize = '';
  const queue = [];
  let running = false;

  // Duplicated tabs inherit sessionStorage. Ask the other tabs whether the
  // stored session is already in use, and if it is, start a new one.
  let channel = null;
  if (typeof BroadcastChannel === 'function') {
    try {
      channel = new BroadcastChannel(CHANNEL_NAME);
      channel.addEventListener('message', (event) => {
        const msg = event.data;
        if (!msg || typeof msg !== 'object' || msg.tab === tab || msg.type !== 'probe') return;
        const mine = session || candidate;
        if (mine && msg.session === mine) channel.postMessage({ type: 'claimed', session: mine, tab });
      });
    } catch {
      channel = null;
    }
  }

  function probe(id) {
    if (!channel) return Promise.resolve(false);
    return new Promise((resolve) => {
      const timer = setTimeout(() => finish(false), PROBE_MS);
      function onMessage(event) {
        const msg = event.data;
        if (msg && msg.type === 'claimed' && msg.session === id && msg.tab !== tab) finish(true);
      }
      function finish(claimed) {
        clearTimeout(timer);
        channel.removeEventListener('message', onMessage);
        resolve(claimed);
      }
      channel.addEventListener('message', onMessage);
      channel.postMessage({ type: 'probe', session: id, tab });
    });
  }

  function persist() {
    if (session) writeStored({ session, view });
  }

  function sizeKey(size) {
    return `${size.cols}x${size.rows}`;
  }

  async function postAction(id, action) {
    const { status, data } = await post(`/api/sessions/${encodeURIComponent(id)}/actions`, serialize(action));
    if (status === 404) throw new ApiError('unknown_session', '', 404);
    if (isRender(data)) return data; // also covers renders that carry an error
    throw errorFrom(status, data);
  }

  async function createSession() {
    const size = getSize();
    const { status, data } = await post('/api/sessions', JSON.stringify({ cols: size.cols, rows: size.rows }));
    if (status >= 200 && status < 300 && isRender(data) && typeof data.session === 'string' && SESSION_ID.test(data.session)) {
      session = data.session;
      candidate = null;
      view = 'lanes';
      serverSize = sizeKey(size);
      persist();
      return data;
    }
    throw errorFrom(status, data);
  }

  // Send one action. If the server no longer knows the session (idle timeout,
  // restart, eviction), silently start a new one and apply the action there.
  async function send(action) {
    if (!session) {
      const fresh = await createSession();
      if (action.type === 'resize') return fresh;
    }
    try {
      return await postAction(session, action);
    } catch (err) {
      if (!(err instanceof ApiError) || err.code !== 'unknown_session') throw err;
      const wantText = view === 'text';
      const fresh = await createSession();
      if (action.type === 'resize') return fresh;
      if (wantText && action.type !== 'view') {
        await postAction(session, { type: 'view', mode: 'text' });
        view = 'text';
        persist();
      }
      return postAction(session, action);
    }
  }

  function accept(render, action) {
    last = render;
    if (action && action.type === 'view' && !render.error) view = action.mode;
    // Use the server's view mode when the render reports it.
    const mode = render.view ?? render.mode;
    if (mode === 'text' || mode === 'lanes') view = mode;
    if (action && action.type === 'resize') serverSize = sizeKey(action);
    persist();
    onRender(render, action);
  }

  async function start() {
    let wantText = false;
    if (candidate) {
      const id = candidate;
      if (!(await probe(id))) {
        const size = getSize();
        // Every action answers with the current render; resize is the harmless one.
        const action = { type: 'resize', cols: size.cols, rows: size.rows };
        try {
          const render = await postAction(id, action);
          session = id;
          candidate = null;
          accept(render, action);
          return;
        } catch (err) {
          // Keep the candidate on network errors so Retry restores it.
          if (!(err instanceof ApiError) || err.code !== 'unknown_session') throw err;
          wantText = view === 'text'; // the old session expired: keep its view mode
        }
      }
      candidate = null;
    }
    if (session) return;
    accept(await createSession(), null);
    if (wantText) {
      const action = { type: 'view', mode: 'text' };
      accept(await postAction(session, action), action);
    }
  }

  async function pump() {
    if (running) return;
    running = true;
    onBusy(true);
    while (queue.length > 0) {
      const item = queue.shift();
      try {
        await item.run();
      } catch (err) {
        const error = err instanceof ApiError ? err : new ApiError('client', String(err?.message ?? err));
        onError(error, () => enqueue(item.run, item.key));
      }
    }
    running = false;
    onBusy(false);
  }

  function enqueue(run, key = '') {
    // Consecutive scrubs or resizes collapse into the latest one.
    const tail = queue[queue.length - 1];
    if (key && tail && tail.key === key) {
      tail.run = run;
      return;
    }
    if (queue.length >= MAX_QUEUE) return;
    queue.push({ run, key });
    pump();
  }

  // make() runs right before the action is sent, so it sees the state left by
  // every earlier action. Returning null skips the action.
  function dispatch(make, key) {
    enqueue(async () => {
      const action = make();
      if (!action) return;
      accept(await send(action), action);
    }, key);
  }

  function seekBy(target) {
    if (!last) return null;
    const index = clampIndex(target(last.index), last.count);
    return index === last.index ? null : { type: 'seek', index };
  }

  return {
    start() {
      enqueue(start, 'start');
    },
    act(action) {
      dispatch(() => action);
    },
    seek(index) {
      dispatch(() => seekBy(() => index), 'seek');
    },
    jump(delta) {
      dispatch(() => seekBy((current) => current + delta));
    },
    toggleView() {
      dispatch(() => ({ type: 'view', mode: view === 'text' ? 'lanes' : 'text' }));
    },
    resize() {
      dispatch(() => {
        const size = getSize();
        if (!session || sizeKey(size) === serverSize) return null;
        return { type: 'resize', cols: size.cols, rows: size.rows };
      }, 'resize');
    },
    load(documentText) {
      dispatch(() => ({ type: 'load', documentText }));
    },
    get view() {
      return view;
    },
  };
}
