# FieldOps

A field-service ops platform on GoFastr v0.102.0, built as cold-start run 2 of the framework's stress test.
What went well and badly is in [FRICTION.md](FRICTION.md).

    gofastr dev            # http://localhost:8080
    go test ./...          # permissions, tenancy, mail, files, audit, search and MCP over real HTTPS
    e2e/run.sh             # the same app in real browsers

Register, create a company, then invite a dispatcher and technicians from Team.
Settings for a server are in `.env.example`. All data and addresses in this repository are made up.
