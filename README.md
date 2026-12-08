# SANset

Offline, read-only SAN path and latency explorer for a dark site (a self-hosted stand-in for NetApp DII).
Design and rules: [CLAUDE.md](CLAUDE.md). Plan: [docs/plan.md](docs/plan.md). Per-source pull design: [docs/sources.md](docs/sources.md). AI (MCP server for the brain, Ask SANset, insights): [docs/ai.md](docs/ai.md). Settings screen: [docs/settings.md](docs/settings.md).

## Status

- Step 1 (done): config, per-source call budgets, a read-only HTTP client, `sanset probe` for Aria and Unisphere.
- Step 2 (done): kuparashit parser, LUN classification, SQLite topology (VM → host → HBA → LUN),
  `sanset collector` with Aria and Unisphere collectors, Kubernetes leader election, vmagent writer.
- Step 3 (done): `sanset api` with the embedded UI: search, Hosts and VMs, VM page with SAN path and latency,
  host page, LUN list, LUN page with the delete check.
- Step 4 (next): MDS, UCS Central, PowerFlex, OpenShift; fabric, flows and maintenance impact pages.

## Build

```sh
make build        # npm ci + UI build, then one static Go binary with the UI embedded: bin/sanset
make test         # go vet, race tests, UI type check
make test-scale   # topology build and list queries at full estate size
```

`npm ci` needs a registry: on the dark site use the internal mirror, or build on the connected side
and carry the binary over (step 5 makes the air-gap bundle). Fonts (Inter, Sora) are bundled in the UI.

The binary is static and makes no outbound calls except to the sources in its config.
It ignores `HTTPS_PROXY`.

## Build a topology from kuparashit exports

```sh
bin/sanset topology -kuparashit /path/to/exports -out topology.db
```

One JSON file per vCenter (`esx`, `vms`, `ds` maps keyed by name). It prints counts and data problems:
`path_host_blind` (a VM's host does not see its LUN), `lun_conflict` (datastore and RDM),
`rdm_no_hosts` (stale RDM), `vm_unknown_host`, `vm_unknown_datastore`.
At full estate scale (36k VMs, 2.5k hosts, 88k LUNs, 1.3M host-LUN links) the build takes about 8 s and the file is about 90 MB.

## Run the collector

```sh
bin/sanset collector -config my-config.yaml
```

- Inside Kubernetes it takes the `sanset-collector` Lease; only the holder polls. Outside, set `election: false`.
- Each source runs on the 5-minute grid with its offset (Aria +30 s, Unisphere +60 s), a 60% deadline,
  its own call budget and a circuit breaker. A cycle never overlaps itself.
- Every cycle asks from the newest stored sample (minus one interval) to now, so missed cycles are refilled
  from Aria and Unisphere history (up to `refill_max`). Resources that came back empty are re-fetched once.
- Samples carry the source timestamp and go to vmagent (`/api/v1/import/prometheus`).
  The last value of every series is re-sent every 5 minutes with its original timestamp (inventory counts at
  the current boundary), so a lost write is filled without inventing data.
- The kuparashit folder is checked every 30 s; topology.db is rebuilt only when an export changed.
- HTTP: `/metrics` (the `sanset_pull_*` metrics), `/healthz`, `/topology.db` (ETag = sha256, for API replicas).

## Run the API and UI

```sh
bin/sanset api -config my-config.yaml   # http://localhost:8081
```

It downloads topology.db from the collector (`collector_url`), checks its sha256, and swaps it in
without a restart. For a quick look at a local file set `api.topology_path` instead.
Latency charts read VictoriaMetrics through `vmauth_url`.
UI development: `cd web && npm run dev` (proxies `/api` to :8081).

## Run the probe

1. Copy `deploy/config.example.yaml`, fill in the real URLs and read-only accounts.
2. Put each password in a file (or env var) the config points at.
3. Run one read-only cycle per source:

```sh
bin/sanset probe -config my-config.yaml                    # human-readable
bin/sanset probe -config my-config.yaml -format markdown   # paste into docs/probe-results.md
bin/sanset probe -config my-config.yaml -source u4p-dc1    # one source only
bin/sanset probe -config my-config.yaml -format markdown -capture /tmp/site-day   # site day
```

Site day (first run on the real estate): [docs/site-day.md](docs/site-day.md). `-capture DIR` saves each answer
sanitized (names, addresses and secrets hashed or redacted) plus a sanitized `probe.md`, safe to carry out after
review. Every run also checks each field the parsers rely on (found / empty / MISSING) and, through
`api.vmauth_url`, which Harvest metrics and labels VictoriaMetrics holds.

What each probe does:

- **Aria**: token login, page through all VMs, then one 5-minute stats query per 1,000 VMs for the last
  two intervals (8 stat keys), token release. Reports VMs without data and the lag of the newest sample.
- **Unisphere**: version check (10.1+ needed), array list, then per array the volume and storage group
  ID lists (`select=id`) and the latest StorageGroup, FEPort, SRP and FEDirector performance values. GET only.

Every probe stays inside its budget (sessions and calls/s) and its cycle deadline (60% of the interval).
The HTTP client refuses any write: GET only, plus POST to the Aria login and stats query endpoints.
