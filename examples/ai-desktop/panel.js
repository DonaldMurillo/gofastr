'use strict';
window.addEventListener('load', async () => {
  const byID = id => document.getElementById(id);
  const model = document.querySelector('select[name=model]');
  const provider = document.querySelector('select[name=provider]');
  const status = byID('status');
  const answer = byID('answer');
  let operation = '';
  let linked = false, streaming = false, review = '';
  function controls(active) {
    provider.disabled = linked || active;
    byID('connect').disabled = active || linked;
    byID('disconnect').disabled = active || !linked;
    byID('confirm').disabled = active || !review;
    byID('draft').disabled = byID('run').disabled = model.disabled = active || !linked || !model.value;
    byID('cancel').disabled = !active;
  }
  try {
    await window.__gofastr.loadModule('desktop');
    const bridge = window.__gofastr.desktop;
    bridge.on('ticket_delta', ({ operation: source, text }) => {
      if (streaming && source === operation) answer.append(document.createTextNode(text));
    });
    provider.onchange = () => { byID('usage').hidden = provider.value !== 'plan'; };
    provider.onchange();
    byID('usage').onclick = () => bridge.call('tickets', 'usage', { provider: provider.value }).catch(() => {
      status.textContent = 'Visit https://chatgpt.com/settings/usage in your system browser.';
    });
    byID('cancel').onclick = () => bridge.call('tickets', 'cancel', { operation }).catch(() => {
      status.textContent = 'Unable to cancel. Try again.';
    });
    async function perform(action) {
      const tickets = Array.from(document.querySelectorAll('input[name=ticket]:checked'), el => Number(el.value));
      if (['draft', 'summarize'].includes(action) && !tickets.length) {
        status.textContent = 'Select at least one ticket.';
        return;
      }
      operation = crypto.getRandomValues(new Uint32Array(4)).join('-');
      const request = { operation, provider: provider.value, model: model.value, tickets, review };
      review = '';
      controls(true);
      byID('cancel').disabled = ['confirm', 'disconnect'].includes(action);
      streaming = action === 'summarize';
      if (action !== 'confirm') answer.textContent = '';
      status.textContent = 'Working…';
      try {
        const result = await bridge.call('tickets', action, request);
        if (['reconnect', 'catalog', 'storage'].includes(result?.problem)) {
          linked = true;
          model.replaceChildren();
          byID('identity').textContent = '';
          if (result.problem === 'storage') {
            status.textContent = 'Protected storage unavailable. Unlock it and choose Disconnect before reconnecting.';
            return;
          }
          status.textContent = result.problem === 'catalog'
            ? 'Models unavailable. Disconnect and check your plan access.'
            : 'Authorization expired. Disconnect and connect again.';
        } else if (action === 'connect') {
          linked = true;
          model.replaceChildren(...(result.models || []).map(id => new Option(id, id)));
          byID('identity').textContent = result.identity;
          status.textContent = model.value ? 'Connected. Select tickets, then summarize or draft.' : 'No available models. Disconnect and check plan access.';
        } else if (action === 'draft') {
          answer.textContent = result.draft.title + ' · ' + result.draft.body;
          review = result.id;
          status.textContent = 'Review the draft before creating this ticket.';
        } else if (action === 'confirm') {
          status.textContent = 'Ticket saved. Reopen Ticket desk to see it in the project.';
        } else if (action === 'disconnect') {
          reset();
          status.textContent = result?.problem === 'revocation'
            ? 'Disconnected locally. Check remote access in ChatGPT settings.' : 'Disconnected';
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
        if (action !== 'confirm') answer.textContent = '';
        if (action === 'disconnect') {
          byID('identity').textContent = '';
          model.replaceChildren();
        }
        if (action === 'confirm') {
          status.textContent = 'Save unconfirmed. Check the project before retrying.';
          return;
        }
        status.textContent = action === 'disconnect'
          ? 'Disconnect could not be confirmed. Check protected storage and retry Disconnect.'
          : 'Stopped. Check permissions, account access and local secure storage, then reconnect.';
      } finally {
        operation = '';
        streaming = false;
        controls(false);
      }
    }
    function reset() {
      linked = false;
      model.replaceChildren(new Option('Connect to list models', ''));
      byID('identity').textContent = '';
    }
    byID('connect').onclick = () => perform('connect');
    byID('disconnect').onclick = () => perform('disconnect');
    byID('draft').onclick = () => perform('draft');
    byID('confirm').onclick = () => perform('confirm');
    byID('run').onclick = () => perform('summarize');
  } catch {
    status.textContent = 'Open this app in GoFastr Desktop.';
  }
});
