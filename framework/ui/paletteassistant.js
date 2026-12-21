// palette-assistant: framework/ui's module for a CommandPalette with an
// Assistant. The reader describes a page in plain words and asks (the
// Ask button, Cmd/Ctrl+Enter, or Enter while the list shows no row); a
// tool-calling model in a core-ui/compute worker answers with an
// open_page call, and the palette opens the href of the command it
// names. The model's words never become a URL: a name that is not one
// of the bar's routes opens nothing and says so.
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

  function say(bar, cfg, key, vars) {
    const status = bar.querySelector('[data-fui-palette-assistant-status]'), text = fill(cfg.words[key], vars || {});
    if (status && status.textContent !== text) status.textContent = text;
  }

  function stop(bar, cfg) {
    runs.get(bar)?.abort();
    runs.delete(bar);
    bar.removeAttribute('aria-busy');
    if (cfg) say(bar, cfg, 'hint');
  }

  // The command the model's open_page call names, by label (any case)
  // or by its exact href; '' when it named none of them.
  function route(cfg, res) {
    const out = res && (res.parsed || res);
    for (const call of (out && out.function_calls) || []) {
      if (!call || call.name !== cfg.tool.name) continue;
      let args = call.arguments;
      if (typeof args === 'string') try { args = JSON.parse(args); } catch { args = null; }
      const page = String(args?.page ?? '').trim().toLowerCase();
      for (const [label, href] of cfg.routes) if (page && (label.toLowerCase() === page || href.toLowerCase() === page)) return href;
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
    bar.setAttribute('aria-busy', 'true');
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
          if (typeof p.progress === 'number') say(bar, cfg, 'loading', { pct: Math.round(p.progress) });
          else if (p.status === 'running') say(bar, cfg, 'asking');
        },
      });
      if (!live()) return;
      const href = route(cfg, res);
      if (!href || NS._originOK?.(href) === false) return say(bar, cfg, 'none', { q });
      say(bar, cfg, 'hint');
      const w = input.closest('[data-cui-widget]');
      if (w) try { NS.closeWidget?.(w.getAttribute('data-cui-widget')); } catch {}
      NS.navigate(href);
    } catch (err) {
      if (!live()) return;
      console.warn('palette-assistant:', err);
      say(bar, cfg, 'error');
    } finally {
      if (runs.get(bar) === ctrl) { runs.delete(bar); bar.removeAttribute('aria-busy'); }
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
    for (const bar of e.detail?.root?.querySelectorAll?.('[data-fui-palette-assistant]') || []) stop(bar);
  });
})();
