// Follows an SSE stream across server restarts. The browser's own retry
// waits about three seconds, longer than a dev server is down.
//
// wire(es) adds the listeners to each new connection. down() runs when one
// drops. A stream the server refuses before it ever opened is given up on,
// unless insist is set.
const follow = (url, wire, { down, insist } = {}) => {
  let tries = 0, opened = false;
  const connect = () => {
    const es = new EventSource(url);
    es.addEventListener('open', () => { tries = 0; opened = true; });
    es.addEventListener('error', () => {
      const refused = es.readyState === EventSource.CLOSED;
      es.close();
      down?.();
      if (refused && !opened && !insist) return;
      setTimeout(connect, refused || ++tries > 20 ? 2000 : 150);
    });
    wire(es);
  };
  connect();
};
