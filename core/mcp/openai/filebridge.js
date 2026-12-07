// File entrypoint resources belong to the host. Never interpret an opaque
// URI as a server path and never send it through a tool as a filesystem path.
(function () {
  "use strict";
  const object = v => v !== null && typeof v === "object" && !Array.isArray(v);
  const nonblank = v => typeof v === "string" && v.trim() === v && v.length > 0;
  const keys = v => object(v) ? Object.keys(v) : [];
  const bytes = v => new TextEncoder().encode(v).length;
  const loneSurrogate = /[\ud800-\udbff](?![\udc00-\udfff])|(?:^|[^\ud800-\udbff])[\udc00-\udfff]/;
  const badName = /[\\/\u0000-\u001f\u007f-\u009f]/;
  const badURI = /[\s\\\u0000-\u001f\u007f-\u009f]/;
  const scheme = /^[A-Za-z][A-Za-z0-9+.-]+:/;
  const fileScheme = /^file:/i;
  function fileURI(input) {
    const f = keys(input).length === 1 ? input.file : null;
    if (keys(f).length !== 2 || typeof f.name !== "string" || typeof f.resourceUri !== "string") {
      throw new Error("Invalid host file input");
    }
    const name = f.name, uri = f.resourceUri;
    if (name.length === 0 || bytes(name) > 1024 || loneSurrogate.test(name) || badName.test(name) ||
        name === "." || name === ".." || !scheme.test(uri) || fileScheme.test(uri) ||
        bytes(uri) > 8192 || loneSurrogate.test(uri) || badURI.test(uri)) {
      throw new Error("Invalid host file input");
    }
    return uri;
  }

  const updateListeners = new WeakMap();
  function listen(app, uri, handler) {
    let routes = updateListeners.get(app);
    if (!routes) {
      routes = new Map();
      updateListeners.set(app, routes);
      app.on("notifications/resources/updated", function (params) {
        for (const fn of [...(routes.get(params.uri) || [])]) fn();
      });
    }
    if (!routes.has(uri)) routes.set(uri, new Set());
    const listeners = routes.get(uri);
    listeners.add(handler);
    return function () { listeners.delete(handler); if (!listeners.size) routes.delete(uri); };
  }

  window.__gofastrOpenAIFile = function (app, handshake, input) {
    if (!window.__gofastrOpenAI(app, handshake).supports("openai/resource")) {
      throw new Error("Unsupported host capability: openai/resource");
    }
    const uri = fileURI(input);
    let etag = null, writable = false, busy = false, generation = 0;
    async function exclusive(fn) {
      if (busy) throw new Error("File operation already pending");
      busy = true;
      try { return await fn(); } finally { busy = false; }
    }
    function invalidate() { etag = null; writable = false; generation++; }
    function contentItem(result, representation) {
      if (!Array.isArray(result?.contents) || result.contents.length !== 1) {
        throw new Error("Invalid host resource response");
      }
      const item = result.contents[0];
      if (!object(item) || item.uri !== uri || typeof item[representation] !== "string") {
        throw new Error("Unexpected host resource response");
      }
      const meta = item._meta && item._meta["openai/resource"];
      etag = object(meta) && nonblank(meta.etag) ? meta.etag : null;
      writable = !!(object(meta) && meta.writable === true && etag);
      return {uri: uri, value: item[representation], writable: writable, etag: etag};
    }
    return {
      read: function (representation) {
        return exclusive(async function () {
          invalidate();
          if (representation !== "text" && representation !== "blob") throw new Error("Invalid representation");
          const started = generation;
          const result = await app.readResource({uri: uri, _meta: {"openai/resource": {representation: representation}}});
          if (started !== generation) throw new Error("Resource changed during read");
          return contentItem(result, representation);
        });
      },
      save: function (replacement, confirmed) {
        return exclusive(async function () {
          if (confirmed !== true || !writable) throw new Error("Explicit intent and a writable version are required");
          if (!object(replacement) || Object.keys(replacement).length !== 1 ||
              (typeof replacement.text !== "string" && typeof replacement.blob !== "string")) throw new Error("Invalid replacement");
          const params = {uri: uri, ifMatch: etag};
          if (typeof replacement.text === "string") params.text = replacement.text;
          else params.blob = replacement.blob;
          invalidate();
          const started = generation;
          const result = await app.request("openai/resources/write", params);
          const outcome = result?.outcome;
          if (outcome === "saved" && nonblank(result.etag)) {
            if (started === generation) { etag = result.etag; writable = true; }
          } else if (outcome !== "conflict" && outcome !== "too-large") {
            throw new Error("Invalid host write outcome");
          }
          return result;
        });
      },
      subscribe: function () { return app.request("resources/subscribe", {uri: uri}); },
      unsubscribe: function () { return app.request("resources/unsubscribe", {uri: uri}); },
      onUpdated: function (handler) {
        if (typeof handler !== "function") throw new Error("Update handler is required");
        return listen(app, uri, function () { invalidate(); handler(); });
      }
    };
  };

  // Explicit read-only allowlist. The actual operation still runs through
  // the normal MCP tool bridge, including server-side authorization.
  window.__gofastrOpenAIWebMCP = async function (app, tools) {
    const context = document.modelContext;
    if (!context || typeof context.registerTool !== "function") return null;
    if (!Array.isArray(tools)) throw new Error("Expected an explicit WebMCP tool allowlist");
    const controller = new AbortController();
    const names = new Set();
    try {
      for (const tool of tools) {
        if (!nonblank(tool.name) || !nonblank(tool.description) ||
            !object(tool.inputSchema) || tool.readOnly !== true || names.has(tool.name)) {
          throw new Error("Only explicitly read-only, unique WebMCP tools are supported");
        }
        const name = tool.name;
        names.add(name);
        await context.registerTool({
          name: name, description: tool.description, inputSchema: tool.inputSchema,
          annotations: {readOnlyHint: true},
          execute: async function (args) {
            if (controller.signal.aborted) throw new Error("WebMCP registration disposed");
            if (!object(args)) throw new Error("Expected object arguments");
            return app.callTool({name: name, arguments: args});
          }
        }, {signal: controller.signal});
      }
    } catch (e) { controller.abort(); throw e; }
    return function () { controller.abort(); };
  };
}());
