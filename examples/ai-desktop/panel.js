'use strict';
window.addEventListener('load', async () => {
  const byID = id => document.getElementById(id);
  const model = document.querySelector('select[name=model]');
  const status = byID('status');
  const answer = byID('answer');
  let busy = false;
  function controls(active) {
    busy = active;
    const linked = !!model.value;
    byID('connect').disabled = active || linked;
    byID('disconnect').disabled = active || !linked;
    byID('run').disabled = model.disabled = active || !linked;
    byID('cancel').disabled = !active || !linked;
  }
  try {
    await window.__gofastr.loadModule('desktop');
    const bridge = window.__gofastr.desktop;
    bridge.on('ticket_delta', text => {
      if (busy) answer.textContent = text;
    });
    byID('cancel').onclick = () => bridge.call('tickets', 'cancel').catch(() => {
      status.textContent = 'Unable to cancel. Try again.';
    });
    async function perform(action) {
      controls(true);
      answer.textContent = '';
      status.textContent = 'Working…';
      try {
        const result = await bridge.call('tickets', action, { model: model.value });
        if (action === 'connect') {
          model.replaceChildren(...result.map(id => new Option(id, id)));
          status.textContent = 'Simulator connected';
        } else if (action === 'disconnect') {
          model.replaceChildren(new Option('Connect to list models', ''));
          status.textContent = 'Disconnected';
        } else {
          answer.textContent = result;
          status.textContent = 'Summary ready';
        }
      } catch {
        answer.textContent = '';
        status.textContent = 'Stopped. Check desktop permissions and try again.';
      } finally {
        controls(false);
      }
    }
    byID('connect').onclick = () => perform('connect');
    byID('disconnect').onclick = () => perform('disconnect');
    byID('run').onclick = () => perform('summarize');
  } catch {
    status.textContent = 'Open this app in GoFastr Desktop.';
  }
});
