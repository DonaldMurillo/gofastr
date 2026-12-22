# FieldOps

A small field-service app built with GoFastr v0.102.0 by an agent that had never used the framework:
the cold-start run 3 from issue 1121. All data in it is made up. See [FRICTION.md](FRICTION.md) for what got in the way.

- **Run it:** put `JWT_SECRET=<32 or more random characters>` in `.env`, then `gofastr dev` and open http://localhost:8080. Register, name a company, and you are its admin.
- **Check it:** `node e2e/run.js` runs the checks for every level against a real build with real browsers. It needs Node, Playwright with Chromium, and openssl. `node e2e/run.js 4` runs one level. `go test ./...` runs the Go tests.
- **Deploy it:** see `deploy/production.env.example`.
- **Connect an agent:** create a token at `/agents` and point an MCP client at `/mcp` with it as a Bearer token.

Level 9 is checked only as far as one machine allows: HTTPS with a local certificate authority and a restart on a new build. It was never put on a public server.
