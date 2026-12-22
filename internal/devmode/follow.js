// Follows an SSE stream across server restarts. The browser's own retry
// waits about three seconds, longer than a dev server is down.
//
// wire(es) adds the listeners to each new connection. down(again) runs when
// one drops, and says whether it will be asked for again; refused() when a
// server answers a stream that was open before with something else. Unless
// insist is set, a stream refused before it ever opened is given up on at
// once, and one refused later after 20 tries, which the console says.
const follow = (url, wire, { down, refused, insist } = {}) => {
  let tries = 0, refusals = 0, opened = false;
  const connect = () => {
    const es = new EventSource(url);
    es.addEventListener('open', () => { tries = 0; opened = true; });
    es.addEventListener('error', () => {
      const no = es.readyState === EventSource.CLOSED;
      es.close();
      tries++;
      refusals = no ? refusals + 1 : 0;
      const over = no && !insist && (!opened || refusals >= 20);
      down?.(!over);
      if (no && opened) refused?.();
      if (over) {
        if (opened) console.warn('[gofastr] the server refused ' + url + ' 20 times in a row, so this tab no longer follows it. Reload the page.');
        return;
      }
      setTimeout(connect, no ? 2000 : tries > 20 ? Math.min(tries * 25, 2000) : 150);
    });
    wire(es);
  };
  connect();
};
