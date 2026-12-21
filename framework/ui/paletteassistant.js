// palette-assistant: framework/ui's module for a CommandPalette with an
// Assistant. The reader describes a page in plain words and asks (the
// Ask button, Cmd/Ctrl+Enter, or Enter while the list shows no row); a
// tool-calling model in a core-ui/compute worker answers with an
// open_page call, and the palette opens the href of the command it
// names, read off the bar's hidden link for it so a locale prefix or
// static base path applies. The model's words never become a URL: a
// name that is not one of the bar's routes opens nothing and says so.
(() => {
  'use strict';
  const NAME = 'palette-assistant', NS = window.__gofastr ||= {};
  NS.loadedModules ||= {};
  if (Object.hasOwn(NS.loadedModules, NAME)) return;
  NS.loadedModules[NAME] = true;

  const doc = document, runs = new WeakMap();
  const cfgOf = bar => { try { return JSON.parse(bar.getAttribute('data-fui-palette-assistant-config')); } catch { return null; } };
  const inputOf = bar => doc.getElementById(bar.getAttribute('data-fui-palette-assistant'));
  const barFor = input => input?.id && doc.querySelector('[data-fui-palette-assistant="' + CSS.escape(input.id) + '"]');
  const fill = (s, v) => String(s || '').replace(/\{\{(\w+)\}\}/g, (_, k) => v[k] ?? '');
  const busy = (bar, on) => {
    const btn = bar.querySelector('[data-fui-palette-ask]');
    if (on) btn?.setAttribute('aria-busy', 'true'); else btn?.removeAttribute('aria-busy');
  };

  function say(bar, cfg, key, vars) {
    const status = bar.querySelector('[data-fui-palette-assistant-status]'), text = fill(cfg.words[key], vars || {});
    if (status && status.textContent !== text) status.textContent = text;
  }

  function stop(bar, cfg) {
    runs.get(bar)?.abort();
    runs.delete(bar);
    busy(bar, false);
    if (cfg) say(bar, cfg, 'hint');
  }

  // The href of the command the model's open_page call names by label,
  // in any case; '' when it named none of them.
  function route(bar, cfg, res) {
    const links = bar.querySelectorAll('[data-fui-palette-assistant-routes] a');
    const out = res && (res.parsed || res);
    for (const call of (out && out.function_calls) || []) {
      if (!call || call.name !== cfg.tool.name) continue;
      let args = call.arguments;
      if (typeof args === 'string') try { args = JSON.parse(args); } catch { args = null; }
      // A page that is not a string breaks the tool's enum: no route.
      if (typeof args?.page !== 'string') continue;
      // The exact label first, then a case-blind match only when one
      // label fits: two labels Go keeps apart can lowercase alike in JS
      // (Greek final sigma), and then the answer names neither.
      const page = args.page.trim(), low = page.toLowerCase();
      let i = cfg.routes.indexOf(page);
      if (i < 0 && page) {
        const hits = cfg.routes.flatMap((label, j) => label.toLowerCase() === low ? [j] : []);
        if (hits.length === 1) i = hits[0];
      }
      if (i >= 0) return links[i]?.getAttribute('href') || '';
    }
    return '';
  }

  async function ask(bar) {
    const cfg = cfgOf(bar), input = inputOf(bar), q = input?.value.trim();
    if (!cfg || !input) return;
    input.focus();
    if (!q) return;
    stop(bar);
    const ctrl = new AbortController(), live = () => !ctrl.signal.aborted && bar.isConnected;
    runs.set(bar, ctrl);
    // Busy marks the Ask button, not the bar: a busy ancestor would hold
    // back what the status line announces.
    busy(bar, true);
    say(bar, cfg, 'asking');
    try {
      await NS.loadModule('compute');
      if (!live()) return;
      const res = await NS.compute.task(cfg.worker, cfg.fn, Object.assign({}, cfg.payload, {
        prompt: q, systemPrompt: cfg.system, tools: [cfg.tool],
      }), {
        signal: ctrl.signal,
        onProgress: p => {
          if (!live() || !p) return;
          if (Number.isFinite(p.progress)) {
            const pct = Math.min(100, Math.max(0, Math.round(p.progress)));
            say(bar, cfg, 'loading', { pct: NS.formatNumber?.(pct) ?? pct });
          }
          else if (p.status === 'running') say(bar, cfg, 'asking');
        },
      });
      if (!live()) return;
      const href = route(bar, cfg, res);
      if (!href || NS._originOK?.(href) === false) return say(bar, cfg, 'none', { q });
      say(bar, cfg, 'hint');
      // A dirty leave-guarded form is asked first, as a link click asks it.
      const w = input.closest('[data-cui-widget]'), go = () => {
        if (w) try { NS.closeWidget?.(w.getAttribute('data-cui-widget')); } catch {}
        NS.navigate(href);
      };
      if (NS._leaveGuard?.ok(document, go) ?? true) go();
    } catch (err) {
      if (!live()) return;
      console.warn('palette-assistant:', err);
      say(bar, cfg, 'error');
    } finally {
      if (runs.get(bar) === ctrl) { runs.delete(bar); busy(bar, false); }
    }
  }

  doc.addEventListener('click', (e) => {
    const btn = e.target.closest?.('[data-fui-palette-ask]'), bar = btn?.closest('[data-fui-palette-assistant]');
    if (!bar) return;
    e.preventDefault();
    ask(bar);
  });

  // Capture phase, ahead of the combobox's Enter: Cmd/Ctrl+Enter always
  // asks, and a plain Enter asks only when the open list shows no row,
  // so Enter never asks over a row the reader could pick instead.
  doc.addEventListener('keydown', (e) => {
    if (e.key !== 'Enter' || e.isComposing || e.keyCode === 229 || e.defaultPrevented || e.shiftKey || e.altKey) return;
    const input = e.target.closest?.('[data-hui-combobox-input]'), bar = barFor(input);
    if (!bar || !input.value.trim()) return;
    const lb = doc.getElementById(input.getAttribute('aria-controls'));
    if (!(e.metaKey || e.ctrlKey) && lb && !lb.hidden && lb.querySelector('[role="option"]:not([hidden]):not([aria-disabled="true"])')) return;
    e.preventDefault();
    ask(bar);
  }, true);

  // New words void the answer being worked out and the one shown.
  doc.addEventListener('input', (e) => {
    const bar = barFor(e.target.closest?.('[data-hui-combobox-input]'));
    if (bar) stop(bar, cfgOf(bar));
  });

  doc.addEventListener('fui:widget-close', (e) => {
    for (const bar of e.detail?.root?.querySelectorAll?.('[data-fui-palette-assistant]') || []) stop(bar, cfgOf(bar));
  });
})();
