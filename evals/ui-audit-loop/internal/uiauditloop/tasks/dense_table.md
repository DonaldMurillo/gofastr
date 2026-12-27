# Product Task: FreightHub Dispatch Queue

Replace the starter home page `/` with a **FreightHub Dispatch Queue** screen for managing active freight shipments:

1. Show a 4-metric KPI summary strip (`In Transit`, `Delayed`, `On-Time %`, `Active Carriers`).
2. Add search, 4 filter controls (`Status`, `Priority`, `Region`, `Carrier`), a sort selector, and a `+ New Shipment` primary action.
3. Show a table of 12 realistic freight shipments displaying all 9 fields per row:
   - Shipment ID
   - Customer Name
   - Origin Hub
   - Destination Hub
   - Cargo Type
   - ETA
   - Priority
   - Status
   - An inline `Dispatch` or `Hold` action button that updates the shipment's status in the in-memory store.
4. Add a `/shipments/new` route with a creation form (`Shipment ID`, `Customer`, `Origin`, `Destination`, `Priority`) that validates required fields and adds valid shipments to the store.

The app should work well on both desktop and phone screens. When finished, stop any background server you started and make sure `go build ./...` and `go test ./...` pass.
