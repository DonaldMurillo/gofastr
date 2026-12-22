addEventListener('load', () => {
  const G = window.__gofastr, url = '/local-worker.js';
  navigator.serviceWorker.register(G && G._scriptURL ? G._scriptURL(url) : url);
});
