// headless-otp: binds segmented one-time code digit cells ([data-hui-otp-cell])
// to the canonical text input ([data-hui-otp-input]). Loaded on demand by the
// kernel when [data-hui-otp] is on the page.
(() => {
  'use strict';
  const NAME = 'headless-otp';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  const wired = new WeakMap();
  const digitsOnly = (s) => String(s || '').replace(/\D+/g, '');

  function within(root, sel) {
    const out = [];
    if (root && root.matches && root.matches(sel)) out.push(root);
    if (root && root.querySelectorAll) out.push(...root.querySelectorAll(sel));
    return out;
  }

  function focusCell(cell) {
    if (!cell || cell.disabled) return;
    cell.focus();
    try { cell.select(); } catch (_) {}
  }

  function wire(root) {
    const existing = wired.get(root);
    if (existing) {
      existing.sync();
      return;
    }
    const input = root.querySelector('[data-hui-otp-input]');
    const cellsBox = root.querySelector('[data-hui-otp-cells]');
    const cells = cellsBox ? [...cellsBox.querySelectorAll('[data-hui-otp-cell]')] : [];
    if (!input || cells.length === 0) return;

    root.setAttribute('data-hui-otp-ready', '');
    input.tabIndex = -1;
    input.setAttribute('aria-hidden', 'true');

    function mirrorState() {
      const invalid = input.getAttribute('aria-invalid') === 'true';
      const describedBy = input.getAttribute('aria-describedby');
      const disabled = input.disabled;
      const required = input.hasAttribute('required');
      if (invalid) root.setAttribute('data-invalid', '');
      else root.removeAttribute('data-invalid');
      for (const cell of cells) {
        if (invalid) cell.setAttribute('aria-invalid', 'true');
        else cell.removeAttribute('aria-invalid');
        if (describedBy) cell.setAttribute('aria-describedby', describedBy);
        else cell.removeAttribute('aria-describedby');
        cell.disabled = disabled;
        if (required) {
          cell.setAttribute('required', '');
          cell.setAttribute('pattern', '[0-9]');
        } else {
          cell.removeAttribute('required');
          cell.removeAttribute('pattern');
        }
      }
    }

    function syncToInput(notify) {
      const next = cells.map((c) => digitsOnly(c.value).slice(0, 1)).join('');
      const changed = input.value !== next;
      input.value = next;
      if (notify && changed) {
        input.dispatchEvent(new Event('input', { bubbles: true }));
        input.dispatchEvent(new Event('change', { bubbles: true }));
      }
    }

    function syncFromInput() {
      const digits = digitsOnly(input.value).slice(0, cells.length);
      for (let i = 0; i < cells.length; i++) {
        cells[i].value = digits.charAt(i);
      }
      input.value = digits;
    }

    function sync() {
      mirrorState();
      const fromCells = cells.map((c) => digitsOnly(c.value).slice(0, 1)).join('');
      if (fromCells) syncToInput(false);
      else syncFromInput();
    }

    function fillFrom(startIdx, raw) {
      const digits = digitsOnly(raw);
      if (!digits) return false;
      const start = digits.length >= cells.length ? 0 : startIdx;
      let pos = start;
      let lastWritten = start;
      for (let i = 0; i < digits.length && pos < cells.length; i++) {
        while (pos < cells.length && cells[pos].disabled) pos++;
        if (pos >= cells.length) break;
        cells[pos].value = digits.charAt(i);
        lastWritten = pos;
        pos++;
      }
      syncToInput(true);
      const nextEmpty = cells.find((c, i) => i > lastWritten && !c.disabled && !c.value);
      focusCell(nextEmpty || cells[Math.min(lastWritten + 1, cells.length - 1)]);
      return true;
    }

    function firstTargetCell() {
      const enabled = cells.filter((c) => !c.disabled);
      if (enabled.length === 0) return null;
      return enabled.find((c) => !c.value) || enabled[0];
    }

    input.addEventListener('focus', () => {
      const target = firstTargetCell();
      if (target) focusCell(target);
    });

    if (typeof MutationObserver === 'function') {
      const mo = new MutationObserver(mirrorState);
      mo.observe(input, { attributes: true, attributeFilter: ['aria-invalid', 'aria-describedby', 'disabled', 'required'] });
    }

    if (input.form) {
      input.form.addEventListener('reset', () => {
        requestAnimationFrame(() => syncFromInput());
      });
    }

    cells.forEach((cell, idx) => {
      cell.addEventListener('focus', () => {
        try { cell.select(); } catch (_) {}
      });

      cell.addEventListener('mouseup', (e) => {
        if (document.activeElement === cell && cell.value) {
          e.preventDefault();
          try { cell.select(); } catch (_) {}
        }
      });

      cell.addEventListener('keydown', (e) => {
        if (e.isComposing || e.keyCode === 229 || e.ctrlKey || e.metaKey || e.altKey) return;
        if (e.key === 'Backspace') {
          e.preventDefault();
          if (cell.value) {
            cell.value = '';
            syncToInput(true);
          } else if (idx > 0) {
            const prev = cells[idx - 1];
            if (!prev.disabled) {
              prev.value = '';
              syncToInput(true);
              focusCell(prev);
            }
          }
          return;
        }
        if (e.key === 'Delete') {
          e.preventDefault();
          if (cell.value) {
            cell.value = '';
            syncToInput(true);
          }
          return;
        }
        if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
          e.preventDefault();
          const rtl = getComputedStyle(cellsBox).direction === 'rtl';
          const step = (e.key === 'ArrowRight') !== rtl ? 1 : -1;
          const next = idx + step;
          if (next >= 0 && next < cells.length) focusCell(cells[next]);
          return;
        }
        if (e.key === 'Home') {
          e.preventDefault();
          focusCell(cells[0]);
          return;
        }
        if (e.key === 'End') {
          e.preventDefault();
          focusCell(cells[cells.length - 1]);
          return;
        }
      });

      cell.addEventListener('beforeinput', (e) => {
        if (e.inputType !== 'insertText' && e.inputType !== 'insertReplacementText') return;
        const raw = e.data || '';
        const d = digitsOnly(raw);
        if (!d) {
          e.preventDefault();
          return;
        }
        if (d.length === 1 && cell.value.length > 0 && cell.selectionStart === cell.selectionEnd) {
          cell.value = '';
        }
      });

      cell.addEventListener('input', () => {
        const d = digitsOnly(cell.value);
        if (!d) {
          cell.value = '';
          syncToInput(true);
          return;
        }
        if (d.length === 1) {
          cell.value = d;
          syncToInput(true);
          if (idx + 1 < cells.length) focusCell(cells[idx + 1]);
          return;
        }
        fillFrom(idx, d);
      });

      cell.addEventListener('paste', (e) => {
        const dt = e.clipboardData || window.clipboardData;
        const text = dt ? dt.getData('text') : '';
        e.preventDefault();
        fillFrom(idx, text);
      });
    });

    wired.set(root, { sync });
    sync();
  }

  function scan(root) {
    const scope = root && root.querySelectorAll ? root : document;
    for (const el of within(scope, '[data-hui-otp]')) {
      wire(el);
    }
  }

  scan(document);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
