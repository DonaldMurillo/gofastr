// rpc-stub.js: static-export RPC affordance. Replaces `rpc` in the `static`
// composition; MUTUALLY EXCLUSIVE with `rpc` (never compose both).
// What it is NOT: no dispatchRPC, no form encoder, no CSRF header read, no
// Attributes: data-cui-rpc, data-cui-open.

  // Install ONCE at script load. The separate static flag also tells shared
  // boot code not to install the live bridge or prefetch src/rpc.js.
  if (!document.__fuiStaticDispatch) {
    document.__fuiStaticDispatch = true;
    document.addEventListener('click', (e) => {
      // data-cui-rpc on a non-FORM element (button, link, etc.), a dead RPC
      // trigger. preventDefault so any legacy <form action> or href doesn't
      const rpc = e.target.closest && e.target.closest('[data-cui-rpc]');
      if (rpc && rpc.tagName !== 'FORM') {
        e.preventDefault();
        _showNavToast(say('runtime.needs_server', 'Needs the Go server.'));
        return;
      }
      // (data-cui-open is handled by widgets-boot-static's eager
      // delegator, it resolves the click against the dumped catalog.
    });
    document.addEventListener('submit', (e) => {
      const form = e.target.closest && e.target.closest('form');
      if (!form) return;
      // data-cui-rpc on a <form>, a dead RPC submit. Same notice.
      if (form.hasAttribute('data-cui-rpc')) {
        e.preventDefault();
        _showNavToast(say('runtime.needs_server', 'Needs the Go server.'));
      }
    });
  }
