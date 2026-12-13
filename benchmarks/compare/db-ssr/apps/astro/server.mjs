import http from "node:http";
import zlib from "node:zlib";
import { handler as ssrHandler } from "./dist/server/entry.mjs";

const port = Number.parseInt(process.env.PORT || "18080", 10);

const server = http.createServer((req, res) => {
  if (req.url && req.url.startsWith("/__bench/")) {
    req.url = "/api/bench/" + req.url.slice("/__bench/".length);
  }
  const ae = req.headers["accept-encoding"] || "";
  if (!ae.includes("gzip")) {
    ssrHandler(req, res);
    return;
  }
  const origWriteHead = res.writeHead.bind(res);
  const origWrite = res.write.bind(res);
  const origEnd = res.end.bind(res);
  const chunks = [];
  let statusCode = 200;
  let headers = {};
  res.writeHead = (code, h) => {
    statusCode = code;
    if (h && typeof h === "object") headers = { ...headers, ...h };
    return res;
  };
  res.write = (chunk) => {
    if (chunk) chunks.push(Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk));
    return true;
  };
  res.end = (chunk) => {
    if (chunk) chunks.push(Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk));
    const body = Buffer.concat(chunks);
    for (const k of res.getHeaderNames()) {
      headers[k] = res.getHeader(k);
    }
    if (body.length >= 256) {
      const gz = zlib.gzipSync(body, { level: 1 });
      delete headers["content-length"];
      headers["content-encoding"] = "gzip";
      headers["vary"] = "Accept-Encoding";
      headers["content-length"] = gz.length;
      origWriteHead(statusCode, headers);
      origEnd(gz);
    } else {
      headers["content-length"] = body.length;
      origWriteHead(statusCode, headers);
      origEnd(body);
    }
  };
  ssrHandler(req, res);
});

server.listen(port, "0.0.0.0", () => {
  console.log(`FieldNotes Astro listening on :${port}`);
});
