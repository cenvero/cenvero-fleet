// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// The terminal inside the app: xterm.js on one side, messages to and from the
// app on the other. Everything a server prints goes to xterm and nowhere else.
"use strict";

const app = window.chrome.webview;
const themes = {
  dark: {
    background: "#121213", foreground: "#dcdcdf", cursor: "#ededef", cursorAccent: "#121213",
    selectionBackground: "#5b93f559", black: "#3a3a3d", red: "#f27067", green: "#5be49b", yellow: "#f2c063", blue: "#7fb0ff",
    magenta: "#d79bff", cyan: "#62d6d6", white: "#c6c6ca", brightBlack: "#85858b", brightRed: "#ff9a8e", brightGreen: "#86f0b6",
    brightYellow: "#ffd98a", brightBlue: "#a8caff", brightMagenta: "#e6bfff", brightCyan: "#93ebeb", brightWhite: "#ffffff",
  },
  light: {
    background: "#fbfbfb", foreground: "#2a2a2d", cursor: "#1b1b1d", cursorAccent: "#fbfbfb",
    selectionBackground: "#2a6bdc40", black: "#1b1b1d", red: "#c0332a", green: "#1a7a45", yellow: "#8f5a00", blue: "#1f5fc4",
    magenta: "#8a3fc0", cyan: "#0f7480", white: "#6b6b70", brightBlack: "#737379", brightRed: "#a92219", brightGreen: "#12663a",
    brightYellow: "#7a4d00", brightBlue: "#174fa8", brightMagenta: "#7430a5", brightCyan: "#0a5f69", brightWhite: "#1b1b1d",
  },
};
const term = new Terminal({
  fontFamily: '"Cascadia Mono", Consolas, monospace',
  fontSize: 13,
  lineHeight: 1.25,
  cursorBlink: true,
  cursorStyle: "bar",
  cursorWidth: 2,
  showCursorImmediately: true,
  fontWeight: 350,
  fontWeightBold: 700,
  scrollback: 10000,
  minimumContrastRatio: 4.5,
  rightClickSelectsWord: false,
  // A program on the server can give a link any text, so the app is told whether it says where it leads.
  linkHandler: { activate: (_, uri, range) => app.postMessage({ type: "link", text: uri, on: linkText(range) === uri }) },
  theme: themes.dark,
});
const linkText = ({ start, end }) => {
  let text = "";
  for (let y = start.y; y <= end.y; y++) text += term.buffer.active.getLine(y - 1)?.translateToString(y < end.y, y === start.y ? start.x - 1 : 0, y === end.y ? end.x : undefined) ?? "";
  return text;
};
const fit = new FitAddon.FitAddon();
term.loadAddon(fit);
term.open(document.getElementById("terminal"));

const encode = (bytes) => {
  let text = "";
  for (let i = 0; i < bytes.length; i += 4096) text += String.fromCharCode(...bytes.subarray(i, i + 4096));
  return btoa(text);
};
term.onData((text) => app.postMessage({ type: "input", data: encode(new TextEncoder().encode(text)) }));
term.onBinary((text) => app.postMessage({ type: "input", data: btoa(text) }));
term.onResize(({ cols, rows }) => app.postMessage({ type: "size", columns: cols, rows }));
term.onBell(() => app.postMessage({ type: "bell" }));

// Ctrl+C copies when something is selected. The app has the clipboard; a server cannot read it.
const copy = () => {
  if (!term.hasSelection()) return false;
  app.postMessage({ type: "copy", text: term.getSelection() });
  term.clearSelection();
  return true;
};
const paste = () => app.postMessage({ type: "paste" });
term.attachCustomKeyEventHandler((event) => {
  if (event.type !== "keydown") return true;
  const key = event.key.toLowerCase();
  if ((event.ctrlKey && !event.altKey && key === "v") || (event.shiftKey && event.key === "Insert")) {
    event.preventDefault();
    paste();
    return false;
  }
  if (event.ctrlKey && !event.altKey && key === "c" && (event.shiftKey || term.hasSelection())) {
    event.preventDefault();
    copy();
    return false;
  }
  // The keys of the app do not come through the page by themselves.
  if (event.ctrlKey && event.shiftKey && !event.altKey && key === "t") {
    event.preventDefault();
    app.postMessage({ type: "float" });
    return false;
  }
  return true;
});
document.addEventListener("contextmenu", (event) => {
  event.preventDefault();
  if (!copy()) paste();
});
for (const kind of ["dragover", "drop"]) document.addEventListener(kind, (event) => event.preventDefault());

app.addEventListener("message", ({ data }) => {
  switch (data.type) {
    case "output": term.write(Uint8Array.from(atob(data.data), (c) => c.charCodeAt(0))); break;
    case "paste": term.paste(data.text); break;
    case "reset": term.reset(); break;
    case "focus": term.focus(); break;
    case "theme":
      term.options.theme = themes[data.text] ?? themes.dark;
      document.documentElement.style.background = term.options.theme.background;
      document.body.style.background = term.options.theme.background;
      break;
    case "reader": term.options.screenReaderMode = data.on; break;
  }
});

// For the test: what is on the screen.
window.screenText = () => {
  const lines = [];
  for (let i = 0; i < term.buffer.active.length; i++) lines.push(term.buffer.active.getLine(i).translateToString(true));
  return lines.join("\n");
};

document.fonts.ready.then(() => {
  fit.fit();
  new ResizeObserver(() => fit.fit()).observe(document.body);
  app.postMessage({ type: "ready", columns: term.cols, rows: term.rows });
});
