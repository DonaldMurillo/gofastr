'use strict';
window.addEventListener('load', async () => {
  const byID = id => document.getElementById(id);
  const model = document.querySelector('select[name=model]');
  const status = byID('status');
  const answer = byID('answer');
  let operation = '';
  let streaming = false;
  function controls(active) {
    const linked = !!model.value;
    byID('connect').disabled = active || linked;
    byID('disconnect').disabled = active || !linked;
    byID('run').disabled = model.disabled = active || !linked;
    byID('cancel').disabled = !active || !linked;
  }
  try {
    await window.__gofastr.loadModule('desktop');
    const bridge = window.__gofastr.desktop;
    bridge.on('ticket_delta', ({ operation: source, text }) => {
      if (streaming && source === operation) answer.textContent = text;
    });
    byID('cancel').onclick = () => bridge.call('tickets', 'cancel', { operation }).catch(() => {
      status.textContent = 'Unable to cancel. Try again.';
    });
    async function perform(action) {
      operation = crypto.getRandomValues(new Uint32Array(4)).join('-');
      streaming = action === 'summarize';
      controls(true);
      byID('cancel').disabled = !streaming;
      answer.textContent = '';
      status.textContent = 'Working…';
      try {
        const result = await bridge.call('tickets', action, { operation, model: model.value });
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
      } catch (error) {
        if (error?.code === 'cancelled' && action !== 'confirm' && action !== 'disconnect') {
          answer.textContent = '';
          status.textContent = 'Cancelled';
          return;
        }
        answer.textContent = '';
        status.textContent = 'Stopped. Check desktop permissions and try again.';
      } finally {
        operation = '';
        streaming = false;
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
