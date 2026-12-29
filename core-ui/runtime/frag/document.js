  const D = document;
  const docEl = D.documentElement;
  const _manifest = name => window['__gofastr_' + name.replace('-', '_')] || _readInlineJSON('gofastr-' + name);
