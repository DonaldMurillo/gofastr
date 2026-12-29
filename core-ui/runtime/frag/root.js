  const rootID = document.currentScript?.getAttribute('data-cui-hydration-root');
  const roots = rootID && document.querySelectorAll('#' + CSS.escape(rootID));
  if (roots?.length !== 1) return;
  const D = roots[0];
  const docEl = D;
  const _manifest = name => name === 'behaviors'
    ? _readInlineJSON('gofastr-root-behaviors')
    : _readInlineJSON('gofastr-root-runtime-modules');
