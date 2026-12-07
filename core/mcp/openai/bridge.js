// Optional OpenAI host adapter. Load after the standard GoFastr widget client.
(function () {
  "use strict";
  window.__gofastrOpenAI = function (app, handshake) {
    const capabilities = (handshake && handshake.hostCapabilities) || {};
    const has = function (name) {
      return [capabilities.extensions, capabilities.experimental].some(function (group) {
        return group && Object.prototype.hasOwnProperty.call(group, name) &&
          group[name] !== null && typeof group[name] === "object" && !Array.isArray(group[name]);
      });
    };
    const unsupported = function (name) {
      return Promise.reject(new Error("Unsupported host capability: " + name));
    };
    return {
      supports: has,
      draft: function (text, target) {
        if (!has("openai/message") || !capabilities.message || !capabilities.message.text) return unsupported("openai/message");
        if (typeof text !== "string" || !text.trim() || !["active", "new"].includes(target)) return Promise.reject(new Error("Invalid draft"));
        // Never fall back to a normal message: that could submit the draft.
        return app.message({role: "user", content: [{type: "text", text: text}],
          _meta: {"openai/message": {target: target, send: false}}});
      },
      context: function (text, title) {
        if (!has("openai/modelContext") || !capabilities.updateModelContext || !capabilities.updateModelContext.text) return unsupported("openai/modelContext");
        if (typeof text !== "string") return Promise.reject(new Error("Invalid context"));
        const content = text ? [{type: "text", text: text}] : [];
        if (content.length && typeof title === "string" && title.trim()) content[0]._meta = {"openai/title": title};
        return app.updateModelContext({content: content});
      },
      deepLink: function () {
        const state = app.hostContext()["openai/deepLink"];
        const url = state && state.url;
        // Return only app-relative navigation state, never navigate the host.
        if (typeof url !== "string" || !url.startsWith("/") || url.startsWith("//") || /[\\#\u0000-\u001f\u007f]/.test(url)) return null;
        return url;
      }
    };
  };
}());
