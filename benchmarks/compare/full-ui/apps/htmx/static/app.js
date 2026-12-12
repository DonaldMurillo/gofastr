document.addEventListener("htmx:beforeSwap", function (evt) {
  if (evt.detail.xhr && evt.detail.xhr.status === 400) {
    evt.detail.shouldSwap = true;
    evt.detail.isError = false;
  }
});

document.addEventListener("htmx:afterSwap", function (evt) {
  const errEl = document.querySelector("[data-bench-form-error]");
  if (errEl) {
    const input = document.querySelector('[data-bench-input="workspace_name"]');
    if (input) {
      input.setAttribute("aria-invalid", "true");
      input.focus();
    }
  }
  const statusEl = document.querySelector("[data-bench-form-status]");
  if (statusEl && statusEl.textContent.trim()) {
    const input = document.querySelector('[data-bench-input="workspace_name"]');
    if (input) input.removeAttribute("aria-invalid");
    window.dispatchEvent(new CustomEvent("pulse-toast", { detail: { title: "Settings saved" } }));
  }
});

document.addEventListener("alpine:init", function () {
  window.Alpine.data("pulseShell", function (commands) {
    return {
      dark: document.documentElement.classList.contains("dark"),
      paletteOpen: false,
      paletteQuery: "",
      paletteIdx: 0,
      commands: commands || [],
      confirmOpen: false,
      confirmTitle: "",
      confirmMessage: "",
      confirmEndpoint: "",
      confirmTrigger: null,
      toasts: [],
      init() {
        window.addEventListener("keydown", (e) => {
          if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "k") {
            e.preventDefault();
            this.openPalette();
          }
        });
        window.addEventListener("pulse-toast", (e) => {
          this.addToast(e.detail && e.detail.title ? e.detail.title : "Done");
        });
        window.addEventListener("pulse-confirm", (e) => {
          const d = e.detail || {};
          this.confirmTitle = d.title || "Confirm";
          this.confirmMessage = d.message || "";
          this.confirmEndpoint = d.endpoint || "";
          this.confirmTrigger = d.trigger || document.activeElement;
          this.confirmOpen = true;
        });
      },
      toggleTheme() {
        this.dark = !this.dark;
        document.documentElement.classList.toggle("dark", this.dark);
        document.documentElement.setAttribute("data-theme", this.dark ? "dark" : "light");
        try { localStorage.setItem("pulse-theme", this.dark ? "dark" : "light"); } catch {}
      },
      openPalette() {
        this.paletteQuery = "";
        this.paletteIdx = 0;
        this.paletteOpen = true;
        this.$nextTick(() => {
          const el = document.querySelector("[data-bench-cmd-input]");
          if (el) el.focus();
        });
      },
      closePalette() {
        this.paletteOpen = false;
      },
      filteredCommands() {
        const q = this.paletteQuery.trim().toLowerCase();
        if (!q) return this.commands;
        return this.commands.filter(
          (c) => c.label.toLowerCase().includes(q) || c.meta.toLowerCase().includes(q)
        );
      },
      paletteKey(e) {
        const list = this.filteredCommands();
        if (e.key === "ArrowDown") {
          e.preventDefault();
          this.paletteIdx = Math.min(list.length - 1, this.paletteIdx + 1);
        } else if (e.key === "ArrowUp") {
          e.preventDefault();
          this.paletteIdx = Math.max(0, this.paletteIdx - 1);
        } else if (e.key === "Enter" && list[this.paletteIdx]) {
          e.preventDefault();
          const href = list[this.paletteIdx].href;
          this.closePalette();
          if (window.htmx) {
            window.htmx.ajax("GET", href, { target: "#main-content", swap: "innerHTML" });
            history.pushState({}, "", href);
          } else {
            window.location.href = href;
          }
        }
      },
      cancelConfirm() {
        this.confirmOpen = false;
        const trig = this.confirmTrigger;
        this.confirmTrigger = null;
        if (trig && typeof trig.focus === "function") {
          this.$nextTick(() => trig.focus());
        }
      },
      async acceptConfirm() {
        const ep = this.confirmEndpoint;
        this.confirmOpen = false;
        if (!ep) return;
        const res = await fetch(ep, { method: "POST" });
        if (res.ok) {
          this.addToast("Service archived");
          if (window.htmx) {
            const nextUrl = window.location.pathname + window.location.search;
            window.htmx.ajax("GET", nextUrl, { target: "#main-content", swap: "innerHTML" });
          }
        }
      },
      addToast(title) {
        const id = Date.now() + Math.random();
        this.toasts.push({ id, title });
        setTimeout(() => {
          this.toasts = this.toasts.filter((t) => t.id !== id);
        }, 4000);
      },
    };
  });
});

document.addEventListener("click", function (evt) {
  const arch = evt.target.closest("[data-bench-archive]");
  if (arch) {
    evt.preventDefault();
    window.dispatchEvent(
      new CustomEvent("pulse-confirm", {
        detail: {
          title: arch.getAttribute("data-confirm-title") || "Archive service?",
          message: "This removes the service from the active catalog.",
          endpoint: arch.getAttribute("data-endpoint"),
          trigger: arch,
        },
      })
    );
    return;
  }
  const copyBtn = evt.target.closest("[data-bench-copy]");
  if (copyBtn) {
    const targetId = copyBtn.getAttribute("data-copy-target");
    const target = targetId && document.getElementById(targetId);
    const text = target ? target.textContent : "";
    const announceCopied = function () {
      copyBtn.textContent = "Copied"; //gofastr:allow(runtimeprose) competitor benchmark app (htmx+alpine)
      copyBtn.setAttribute("data-copied", "true");
      window.dispatchEvent(new CustomEvent("pulse-toast", { detail: { title: "Copied slug" } }));
    };
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(announceCopied, announceCopied);
    } else {
      announceCopied();
    }
    return;
  }
  const pwBtn = evt.target.closest("[data-bench-pw-toggle]");
  if (pwBtn) {
    const inp = pwBtn.closest("[data-bench-pw-wrap]")?.querySelector("input");
    if (inp) {
      const showing = inp.type === "text";
      inp.type = showing ? "password" : "text";
      pwBtn.setAttribute("aria-pressed", showing ? "false" : "true");
      pwBtn.textContent = showing ? "Show" : "Hide"; //gofastr:allow(runtimeprose) competitor benchmark app (htmx+alpine)
    }
    return;
  }
  const tab = evt.target.closest('[role="tab"][data-tab-index]');
  if (tab) {
    activateTab(tab);
  }
});

document.addEventListener("keydown", function (evt) {
  if (evt.isComposing) return;
  const tab = evt.target.closest('[role="tab"][data-tab-index]');
  if (!tab) return;
  const root = tab.closest("[data-bench-tabs]");
  if (!root) return;
  const tabs = Array.from(root.querySelectorAll('[role="tab"][data-tab-index]'));
  const idx = tabs.indexOf(tab);
  if (idx < 0) return;
  const rtl = getComputedStyle(root).direction === "rtl";
  const step = rtl ? -1 : 1;
  let next = -1;
  if (evt.key === "ArrowRight") next = (idx + step + tabs.length) % tabs.length;
  else if (evt.key === "ArrowLeft") next = (idx - step + tabs.length) % tabs.length;
  else if (evt.key === "Home") next = 0;
  else if (evt.key === "End") next = tabs.length - 1;
  if (next >= 0) {
    evt.preventDefault();
    tabs[next].focus();
    activateTab(tabs[next]);
  }
});

function activateTab(btn) {
  const root = btn.closest("[data-bench-tabs]");
  if (!root) return;
  const idx = btn.getAttribute("data-tab-index");
  root.querySelectorAll('[role="tab"][data-tab-index]').forEach(function (t) {
    const active = t.getAttribute("data-tab-index") === idx;
    t.setAttribute("aria-selected", active ? "true" : "false");
    t.setAttribute("tabindex", active ? "0" : "-1");
  });
  root.querySelectorAll('[role="tabpanel"][data-tab-panel]').forEach(function (p) {
    p.hidden = p.getAttribute("data-tab-panel") !== idx;
  });
}
