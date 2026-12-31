  const D = document;
  const docEl = D.documentElement;
  const _one = s => D.querySelector(s);
  const _all = s => D.querySelectorAll(s);
  const _manifest = name => window['__gofastr_' + name.replace('-', '_')] || _readInlineJSON('gofastr-' + name);
