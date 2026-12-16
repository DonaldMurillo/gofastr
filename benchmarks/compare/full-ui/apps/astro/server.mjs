import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import zlib from "node:zlib";
import { handler as ssrHandler } from "./dist/server/entry.mjs";

const clientDir = path.resolve("./dist/client");
const port = Number.parseInt(process.env.PORT || "18080", 10);

const mimeTypes = {
  ".js": "application/javascript; charset=utf-8",
  ".mjs": "application/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml",
  ".json": "application/json; charset=utf-8",
  ".html": "text/html; charset=utf-8",
};

function sendGzippable(req, res, statusCode, headers, bodyBuf) {
  const ae = req.headers["accept-encoding"] || "";
  if (ae.includes("gzip") && bodyBuf.length >= 256) {
    const gz = zlib.gzipSync(bodyBuf);
    res.writeHead(statusCode, {
      ...headers,
      "Content-Encoding": "gzip",
      Vary: "Accept-Encoding",
      "Content-Length": gz.length,
    });
    res.end(gz);
  } else {
    res.writeHead(statusCode, { ...headers, "Content-Length": bodyBuf.length });
    res.end(bodyBuf);
  }
}

const server = http.createServer((req, res) => {
  if (req.url && req.url.startsWith("/__bench/")) {
    req.url = "/api/bench/" + req.url.slice("/__bench/".length);
  }
  const urlPath = (req.url || "/").split("?")[0];
  if (req.method === "GET" && urlPath.startsWith("/_astro/")) {
    const safeRel = path.normalize(urlPath).replace(/^(\.\.(\/|\\|$))+/, "");
    const filePath = path.join(clientDir, safeRel);
    if (filePath.startsWith(clientDir) && fs.existsSync(filePath) && fs.statSync(filePath).isFile()) {
      const ext = path.extname(filePath);
      const buf = fs.readFileSync(filePath);
      sendGzippable(
        req,
        res,
        200,
        {
          "Content-Type": mimeTypes[ext] || "application/octet-stream",
          "Cache-Control": "public, max-age=31536000, immutable",
        },
        buf
      );
      return;
    }
  }

  // Buffer SSR response to apply fair gzip compression matching GoFastr/HTMX/Next.js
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
  let capturedHeaders = {};

  res.writeHead = (code, reasonOrHeaders, maybeHeaders) => {
    statusCode = code;
    const hdrs = typeof reasonOrHeaders === "object" ? reasonOrHeaders : maybeHeaders;
    if (hdrs) {
      for (const [k, v] of Object.entries(hdrs)) {
        capturedHeaders[k.toLowerCase()] = v;
      }
    }
    return res;
  };
  res.write = (chunk) => {
    if (chunk) chunks.push(Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk));
    return true;
  };
  res.end = (chunk) => {
    if (chunk) chunks.push(Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk));
    const buf = Buffer.concat(chunks);
    const merged = { ...res.getHeaders(), ...capturedHeaders };
    delete merged["content-length"];
    res.writeHead = origWriteHead;
    res.write = origWrite;
    res.end = origEnd;
    sendGzippable(req, res, statusCode, merged, buf);
    return res;
  };

  ssrHandler(req, res);
});

server.listen(port, "0.0.0.0", () => {
  console.log(`PulseBench Astro SSR listening on :${port}`);
});
