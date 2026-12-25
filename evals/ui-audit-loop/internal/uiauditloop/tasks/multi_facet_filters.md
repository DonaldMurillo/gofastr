# Product Task: CloudOps Incident Catalog

Replace the starter home page `/` with a **CloudOps Incident Catalog** screen for triaging production incidents:

1. Show a 4-metric KPI summary strip (`Open P1s`, `MTTR`, `Affected Services`, `On-Call Engineers`).
2. Add search, 4 filter controls (`Severity`, `Service`, `Region`, `Owner Team`), a sort selector, and a `+ Declare Incident` primary action.
3. Show a filterable catalog/table of 12 realistic production incidents displaying:
   - Incident Key
   - Summary
   - Service
   - Region
   - Owner Team
   - Severity
   - Elapsed Time
   - Status
   - An inline `Acknowledge` or `Resolve` action button that updates the incident's status in the in-memory store.
4. Add an `/incidents/new` route with a creation form (`Title`, `Service`, `Severity`, `Region`) that validates required fields and adds valid incidents to the store.

The app should work well on both desktop and phone screens. When finished, stop any background server you started and make sure `go build ./...` and `go test ./...` pass.
