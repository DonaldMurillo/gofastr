// Keyboard dismissal and focus containment for modal/popover widgets. Loaded
// only when a mounted widget requests Escape handling or owns a backdrop.
(function () {
  'use strict';
  const G = window.__gofastr;
  G.loadModule?.('overlay')?.catch(() => {});
  // A modal <dialog> outside the top layer's root (the confirm module's,
  // opened with showModal over a widget) owns the keyboard while it
  // shows: the browser makes everything else inert and closes it on
  // Escape itself, so neither handler below may act for the widget.
  // Widget roots that are themselves <dialog>s are layers of the stacks
  // below, not foreign.
  const foreign = (root) => {
    if (G._overlay) return G._overlay.hasForeignModal(root, 'data-cui-widget');
    let d = [];
    try { d = document.querySelectorAll('dialog:modal:not([data-cui-widget])'); } catch (_) {}
    return [...d].some(x => !(root && root.contains(x)));
  };

  if (!document.__fuiModalEsc) {
    document.__fuiModalEsc = true;
    document.addEventListener('keydown', G._wEsc = function (e) {
      if (e.key !== 'Escape' || e.isComposing || e.keyCode === 229) return;
      // The newest layer owns Escape: the top popover when it opened
      // above the top modal (one opened before sits under the scrim),
      // else the top modal. A layer that refuses Escape still owns it,
      // so the key never reaches the layer below.
      const reg = (n) => n && G._widgets && Object.prototype.hasOwnProperty.call(G._widgets, n)
        ? G._widgets[n]
        : undefined;
      const ms = G._modalStack || [], ps = G._popoverStack || [];
      const mName = ms[ms.length - 1], pName = ps[ps.length - 1];
      const m = reg(mName), p = reg(pName);
      const name = p && (!m || (p.seq || 0) > (m.seq || 0)) ? pName : mName;
      const top = name === pName ? p : m;
      if (top && top.closeOnEscape && !foreign(top.root)) {
        // preventDefault: the key is spent, so no dialog under the
        // closed layer receives it again as a cancel.
        e.preventDefault();
        e.stopPropagation();
        G.closeWidget(name);
      }
    });
  }

  if (!document.__fuiModalTab) {
    document.__fuiModalTab = true;
    document.addEventListener('keydown', function (e) {
      if (e.key !== 'Tab' || !G._modalStack || !G._modalStack.length) return;
      const name = G._modalStack[G._modalStack.length - 1];
      const root = G._widgets && Object.prototype.hasOwnProperty.call(G._widgets, name)
        ? G._widgets[name]?.root
        : undefined;
      // A modal <dialog> root keeps the page inert from the moment it
      // opens, so before this module loads Tab can reach only the browser
      // UI, never the page (#753); once loaded, Tab wraps inside it.
      if (!root || foreign(root)) return;
      if (G._overlay) { G._overlay.trapTab(e, root); return; }
      e.preventDefault();
      G.loadModule?.('overlay')?.catch(() => {});
    }, true);
  }

  // Document-level handlers read the live modal/popover stacks, so no
  // rescan hook is needed, just the loader's loaded flag.
  (G.loadedModules ||= {}).widgetfocus = true;
})();
