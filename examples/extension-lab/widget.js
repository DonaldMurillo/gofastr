(function () {
  "use strict";
  const app = window.__gofastrMcpApp;
  const note = document.getElementById("note");
  const status = document.getElementById("status");
  const saved = document.getElementById("saved-note");
  const host = document.getElementById("host");
  const controls = [note, document.getElementById("save"), document.getElementById("clear")];
  let busy = false;

  function enable(enabled) {
    controls.forEach(function (control) { control.disabled = !enabled; });
  }

  function setStatus(text, failed) {
    status.textContent = text;
    status.toggleAttribute("data-error", failed === true);
  }

  function render(result) {
    const value = result && result.structuredContent && result.structuredContent.note;
    if (typeof value !== "string" || result.isError) throw new Error("Tool did not return a valid note.");
    note.value = value;
    saved.textContent = value || "No note yet.";
  }

  async function submit(value) {
    if (busy) return;
    busy = true;
    enable(false);
    setStatus("Validating with MCP…");
    try {
      const result = await app.callTool({name: "lab_validate_note", arguments: {note: value}});
      render(result);
      setStatus("MCP round trip succeeded.");
    } catch (error) {
      setStatus(error && error.message ? error.message : "MCP call failed.", true);
    } finally {
      busy = false;
      enable(true);
      note.focus();
    }
  }

  document.getElementById("note-form").addEventListener("submit", function (event) {
    event.preventDefault();
    submit(note.value);
  });
  document.getElementById("clear").addEventListener("click", function () { submit(""); });

  document.getElementById("save").addEventListener("click", function () { submit(note.value); });
  note.addEventListener("keydown", function (event) {
    if (event.isComposing || event.keyCode === 229) return;
    if (event.key === "Enter" && (event.ctrlKey || event.metaKey)) {
      event.preventDefault();
      submit(note.value);
    }
  });

  app.connect({availableDisplayModes: ["inline", "fullscreen"]}).then(function (result) {
    const info = result.hostInfo || {};
    host.textContent = (info.name || "Unknown host") + " · " + (info.version || "unknown version");
    setStatus("Connected. Enter a synthetic note to test the bridge.");
    enable(true);
    observeSize();
  }).catch(function () {
    setStatus("MCP host unavailable. Open this widget in a compatible client.", true);
  });

  function observeSize() {
    if (typeof ResizeObserver !== "function") return;
    const observer = new ResizeObserver(function () {
      app.sizeChanged({height: document.documentElement.scrollHeight});
    });
    observer.observe(document.getElementById("app"));
    app.onResourceTeardown(function () { observer.disconnect(); });
  }
}());
