// A local SMTP catcher. rejectFirst messages get a 451, so the queue must retry.
const net = require('net');

function catcher(port, rejectFirst = 0) {
  const messages = [];
  let rejected = 0;
  const server = net.createServer((s) => {
    let data = null, rcpt = [], buffer = '';
    s.on('error', () => {});
    s.write('220 catcher ready\r\n');
    s.on('data', (chunk) => {
      buffer += chunk;
      for (let i; (i = buffer.indexOf('\r\n')) >= 0;) {
        const line = buffer.slice(0, i);
        buffer = buffer.slice(i + 2);
        if (data !== null) {
          if (line !== '.') { data += line + '\n'; continue; }
          if (rejected < rejectFirst) { rejected++; s.write('451 try again later\r\n'); }
          else { messages.push({ rcpt, data }); s.write('250 stored\r\n'); }
          data = null; rcpt = [];
        } else if (/^DATA/i.test(line)) { data = ''; s.write('354 go on\r\n'); }
        else if (/^QUIT/i.test(line)) { s.end('221 bye\r\n'); }
        else { if (/^RCPT TO/i.test(line)) rcpt.push(line.slice(8)); s.write('250 ok\r\n'); }
      }
    });
  });
  return new Promise((resolve, reject) => {
    server.on('error', reject);
    server.listen(port, '127.0.0.1', () => resolve({ messages, rejected: () => rejected, close: () => new Promise((r) => server.close(r)) }));
  });
}

module.exports = { catcher };
