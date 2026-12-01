// Display-only xterm.js terminal: frames come from the server already rendered;
// the terminal never sends input anywhere.
import { Terminal } from '@xterm/xterm';
import { FitAddon } from '@xterm/addon-fit';

// Limits of the server's resize action.
export const MIN_COLS = 40;
export const MAX_COLS = 300;
export const MIN_ROWS = 15;
export const MAX_ROWS = 120;

const FONT_SIZES = [14, 13, 12, 11, 10];
const RESIZE_DEBOUNCE_MS = 150;

// Only printable text, "\n" and SGR colour sequences reach xterm. The server
// already sanitises frames; this is defence in depth so a frame can never
// change terminal modes, titles, links or the clipboard. One pass matches an
// escape sequence (CSI, OSC, DCS/SOS/PM/APC or a two-byte escape) or a single
// C0/C1 control character other than "\n"; only SGR sequences are kept.
const UNSAFE =
  /\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)?|[PX^_][^\x1b]*(?:\x1b\\)?|[\x20-\x7e])?|[\x00-\x09\x0b-\x1a\x1c-\x1f\x7f-\x9f]/g;
const SGR = /^\x1b\[[0-9;:]*m$/;

export function sanitizeFrame(frame) {
  return String(frame).replace(UNSAFE, (match) => (SGR.test(match) ? match : ''));
}

function clamp(value, min, max) {
  return Math.min(max, Math.max(min, value));
}

export function createTerminal(container, { onResize }) {
  const term = new Terminal({
    disableStdin: true,
    cursorBlink: false,
    cursorStyle: 'block',
    cursorInactiveStyle: 'none',
    convertEol: false,
    scrollback: 200,
    fontFamily:
      'ui-monospace, "Cascadia Mono", "Cascadia Code", "JetBrains Mono", "SF Mono", Menlo, Consolas, "DejaVu Sans Mono", "Liberation Mono", monospace',
    fontSize: FONT_SIZES[0],
    // A little extra height so underscores (filter_code, needs_parts) aren't
    // clipped at the bottom of each row by fonts like DejaVu Sans Mono.
    lineHeight: 1.1,
    allowProposedApi: false,
    screenReaderMode: false,
    theme: {
      background: '#0d1117',
      foreground: '#d5dde6',
      cursor: '#0d1117',
      cursorAccent: '#0d1117',
      selectionBackground: '#2a3b4f',
      black: '#1b2129',
      red: '#f2877c',
      green: '#8fcf9d',
      yellow: '#e8c07d',
      blue: '#7fb8ef',
      magenta: '#c7a0ee',
      cyan: '#6fc6c0',
      white: '#c9d1d9',
      brightBlack: '#5f6c7a',
      brightRed: '#ffa198',
      brightGreen: '#a9e0b5',
      brightYellow: '#f3d38f',
      brightBlue: '#a5cdf5',
      brightMagenta: '#dcbdf7',
      brightCyan: '#94dcd6',
      brightWhite: '#f0f4f8',
    },
  });
  const fit = new FitAddon();
  term.loadAddon(fit);

  // The terminal is a picture of the replay: never let xterm handle keys, so
  // the page-level shortcuts receive them even when the terminal has focus.
  term.attachCustomKeyEventHandler(() => false);
  term.open(container);
  if (term.textarea) {
    term.textarea.tabIndex = -1;
    term.textarea.setAttribute('aria-hidden', 'true');
  }

  let lastFrame = null;
  let debounceTimer = 0;
  let lastNotified = '';

  // Largest font size at which the minimum column count still fits, so a
  // 375 px phone never needs horizontal scrolling.
  function chooseFontSize() {
    for (const size of FONT_SIZES) {
      if (term.options.fontSize !== size) term.options.fontSize = size;
      const proposed = fit.proposeDimensions();
      if (!proposed || proposed.cols >= MIN_COLS) return proposed;
    }
    return fit.proposeDimensions();
  }

  // Fit the terminal to its container, clamped to what the server accepts,
  // and return the resulting size.
  function fitNow() {
    const proposed = chooseFontSize();
    if (!proposed || !Number.isFinite(proposed.cols) || !Number.isFinite(proposed.rows)) {
      return { cols: term.cols, rows: term.rows };
    }
    const cols = clamp(Math.floor(proposed.cols), MIN_COLS, MAX_COLS);
    const rows = clamp(Math.floor(proposed.rows), MIN_ROWS, MAX_ROWS);
    if (cols !== term.cols || rows !== term.rows) {
      term.resize(cols, rows);
      // xterm reflowed the old frame; always redraw the next one.
      lastFrame = null;
    }
    return { cols, rows };
  }

  function notify() {
    const size = fitNow();
    const key = `${size.cols}x${size.rows}`;
    if (key !== lastNotified) {
      lastNotified = key;
      onResize(size);
    }
  }

  const observer = new ResizeObserver(() => {
    clearTimeout(debounceTimer);
    debounceTimer = setTimeout(notify, RESIZE_DEBOUNCE_MS);
  });
  observer.observe(container);

  function render(frame) {
    const clean = sanitizeFrame(frame).replace(/\n+$/, '');
    if (clean === lastFrame) return;
    lastFrame = clean;
    term.reset();
    // Hide the cursor locally (reset() shows it again), then draw the frame.
    term.write('\x1b[?25l' + clean.replace(/\n/g, '\r\n'), () => term.scrollToTop());
  }

  return {
    render,
    // Size to report when creating a session; also marks it as already sent.
    initialSize() {
      const size = fitNow();
      lastNotified = `${size.cols}x${size.rows}`;
      return size;
    },
    size() {
      return { cols: term.cols, rows: term.rows };
    },
  };
}
