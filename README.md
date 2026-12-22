# FieldOps

A field-service operations platform: customers, sites, technicians and jobs, for several companies on one deployment. It was built in a cold-start test of GoFastr v0.102.0. All data in it is made up.

## Run it

```bash
gofastr dev            # http://localhost:8080
node e2e/level1.js     # browser checks, levels 1 to 8 and 10
e2e/level9.sh          # production build, HTTPS and a redeploy, on this machine
```

The browser checks need Node and Playwright. Level 5 needs `SMTP_HOST=127.0.0.1`, `SMTP_PORT=2525` and `SMTP_ALLOW_CLEARTEXT=true` in `.env`; it starts its own mail catcher.

## Deploy it

Point a domain at a Linux server, open port 443, fill in `prod.env` from `.env.example`, then run:

```bash
gofastr deploy root@fieldops.example --name fieldops --domain fieldops.example --env-file prod.env
```

SQLite, uploads and certificates stay in `/var/lib/fieldops` between releases. This step has not been run: it needs a server and a domain.
