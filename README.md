# SANset

Offline, read-only SAN path and latency explorer for a dark site (a self-hosted stand-in for NetApp DII).
Design and rules: [CLAUDE.md](CLAUDE.md). Plan: [docs/plan.md](docs/plan.md). Per-source pull design: [docs/sources.md](docs/sources.md).

## Status

- Step 1 (done): config, per-source call budgets, a read-only HTTP client, `sanset probe` for Aria and Unisphere.
- Step 2 (in progress): kuparashit export parser, LUN classification, SQLite topology with the VM → host → HBA → LUN path.
  Next: Aria and Unisphere collectors.

## Build

```sh
CGO_ENABLED=0 go build -ldflags "-X main.version=$(git describe --always)" -o bin/sanset ./cmd/sanset
go test ./...
```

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

## Run the probe

1. Copy `deploy/config.example.yaml`, fill in the real URLs and read-only accounts.
2. Put each password in a file (or env var) the config points at.
3. Run one read-only cycle per source:

```sh
bin/sanset probe -config my-config.yaml                    # human-readable
bin/sanset probe -config my-config.yaml -format markdown   # paste into docs/probe-results.md
bin/sanset probe -config my-config.yaml -source u4p-dc1    # one source only
```

What each probe does:

- **Aria**: token login, page through all VMs, then one 5-minute stats query per 1,000 VMs for the last
  two intervals (8 stat keys), token release. Reports VMs without data and the lag of the newest sample.
- **Unisphere**: version check (10.1+ needed), array list, then per array the volume and storage group
  ID lists (`select=id`) and the latest StorageGroup, FEPort, SRP and FEDirector performance values. GET only.

Every probe stays inside its budget (sessions and calls/s) and its cycle deadline (60% of the interval).
The HTTP client refuses any write: GET only, plus POST to the Aria login and stats query endpoints.
