# NVMe/FC and NVMe/TCP paths

ESXi hosts can reach storage over NVMe-oF instead of SCSI: NVMe/FC (same HBAs, same fabric, same zoning)
or NVMe/TCP (a software adapter on a NIC, straight to the array's IP; no HBA, no FI port-channel, no MDS port).
SANset draws both in the VM-to-device path and counts them right in the impact checks.

## What is read

| Source | What | Since |
|---|---|---|
| vCenter | `config.storageDevice.nvmeTopology` of each host: adapters, controllers (`subnqn`, `name`, `transportType`, `controllerNumber`), attached namespaces (`name` such as `eui.…` or `uuid.…`, `id` = NSID). Asked only from API 7.0 and later. The path state comes from the host's multipath info on the same adapter (active = optimized, standby = non-optimized, dead = inaccessible). | vSphere 7.0 |
| kuparashit esx export | an optional `NVMe Controllers` list per host (esxcli-like keys, see below). Read only when it is there. | any |
| Unisphere | the volume's `nguid` on 10.5 and later. If the server refuses the field it is dropped and remembered, the rest of the read goes on. | 10.5 |
| ONTAP (Harvest, topology) | NVMe namespaces as before (`ONTAPNamespaces`); now also linked when ESXi lists them as `uuid.<32 hex>`. | |

No new calls: the vCenter property rides on the hourly host read; the Unisphere field on the volume list.

### kuparashit form

Any of these keys, any case and spacing: `NVMe Controllers`, `nvme`, `controllers`, `nvmeof`. Each record:

```json
{"Adapter": "vmhba64", "Transport Type": "TCP",
 "Subsystem NQN": "nqn.1988-11.com.dell:powermax:00:000120000005",
 "Name": "nqn.1988-11.com.dell:powermax:00:000120000005#vmhba64#10.50.0.11:4420",
 "Controller Number": 258, "Transport Address": "10.50.0.11:4420", "Host WWPN": "",
 "Attached Namespaces": [{"Device Name": "eui.0302…", "Namespace ID": 1, "ANA State": "AO"}]}
```

Missing fields are taken from the controller name (`<nqn>#<vmhba>#<ip:port>`, ESXi's form). The ANA state accepts
`AO`/`ANO`/`INACCESSIBLE`/`PL`, `optimized`, `active unoptimized`, or HPP's `Path Config` text
(`{ANA_GRP_id=6,ANA_GRP_state=AO,health=UP}`). A list or a map keyed by controller both work.

## How it is built

Tables `nvme_ctrls` (host, adapter, transport, NQN, controller, address, host WWPN) and `nvme_paths`
(host, device, NSID, ANA state). Then:

- **NVMe/TCP only**: the host's lanes for that device become IP lanes (`wwpn ''`), like PowerFlex and iSCSI.
  Fabric, switch, port and FI failures do not cut them; the two-failure sweep skips them. A host down still does.
- **NVMe/FC**: lanes stay on the HBAs that have a controller for the device; other HBAs' lanes are dropped.
  The ANA state marks the zoned target the controller names (optimized / non-optimized on the target card).
- A device with both FC and TCP controllers keeps the FC lanes only (impact is then too careful, never too kind).
- Search: kind `nqn` per subsystem; a LUN's search text holds its NQNs.

### PowerMax device link

A PowerMax NVMe device has no NAA 6, so it is found by:

1. `eui.<nguid>` (or the bare 32 hex) when Unisphere gives the nguid (10.5 and later).
2. Otherwise the device id and serial inside the eui (Dell's examples show the device id in ASCII and the
   array serial at the end). Only a single match links; leading zeros dropped by Unisphere are put back.

The build issue `nvme_powermax` says how many were linked each way.

## Where it shows

- **VM page, SAN path**: one card per NVMe/TCP controller in the IP lane ("vmhba64 to 10.50.0.11:4420", ANA state);
  an inaccessible controller turns its card red. FC lanes say "NVMe/FC" next to the fabric.
- **Host page**: "NVMe controllers" (device, adapter, target, subsystem, state).
- **LUN page**: "NVMe paths" (each host's controllers for the namespace).
- **NVMe paths** page (`/nvme`, under Find): first the hosts without NVMe redundancy, one line each
  ("esx-r09-02: 4 of 4 namespaces on one controller only, lost 10.51.155.11:4420"), then subsystems by NQN with
  their array linked, hosts, namespaces, paths and states. Every path is folded until a subsystem, state or
  transport is picked (the healthy paths are most rows and say little).
- **Maintenance impact and Two failures**: TCP paths are not affected by fabric parts.

## API and tool

- `GET /api/nvme/subsystems?q=` subsystems by NQN.
- `GET /api/nvme/paths?nqn=&vc=&host=&naa=&state=problem|<ana>&transport=fc|tcp&limit=&offset=` paged rows.
- `GET /api/nvme/hosts?limit=&offset=` hosts with a namespace on one usable controller or none (inaccessible and
  persistent-loss paths are not usable), worst first: `Namespaces`, `OneCtrl`, `NoCtrl`, `Lost` (namespaces that had
  a second controller and lost it; the rest were set up with one), `LostTargets`, `Transports`.
- MCP tool `nvme_paths` (read-only): no filter lists subsystems, any filter lists paths.

## Demo and sansim

- Demo: cluster WEB-PROD reaches 4 PowerMax devices (datastores `NVT_01`-`NVT_04`) over NVMe/TCP (vmhba64, two
  controllers on 10.50.x and 10.51.x); one host's second controller is inaccessible. Cluster NA-SQL reaches 2 ONTAP
  namespaces (`NVF_01`, `NVF_02`, subsystem `ss_esx_nvme`) over NVMe/FC, optimized on the owning node.
  The story calls the TCP array "PowerMax 10.5"; the array's version field is left as it was (other demo stories use it).
- sansim: every 20th ESXi cluster (index 3, 23, …, not a NetApp one) uses NVMe/TCP to its PowerMax devices;
  NetApp namespaces get NVMe/FC controllers per HBA and LIF. Unisphere 10.5 servers give the `nguid`.

## Assumptions

- PowerMax subsystem NQN `nqn.1988-11.com.dell:powermax:00:<serial>`. Only used to name the array; not needed to link.
- Unisphere 10.5 volume attribute named `nguid` (not found in Dell's public 10.2 changelog). Any key containing
  `nguid` is read; refused fields are dropped.
- PowerMax NGUID layout (device id in ASCII, serial digits at the end) is inferred from Dell KB 000213232's example.
  Used only when the nguid is not given, and only on a single match.
- ESXi controller name `<subnqn>#<vmhba>#<ip:port>` (NetApp's ESXi 8 NVMe host guide).
- HPP "active unoptimized" = ANA non-optimized; vCenter path state standby = non-optimized. vCenter has no ANA field.
- The kuparashit NVMe key names above are a guess at what the export will hold; parsing accepts many spellings.
- PowerFlex 4.x NVMe/TCP: not modelled on its own. A PowerFlex volume seen through an NVMe controller gets lanes the
  same way; its NQN is recognised (system id).

## Sources

- NetApp, "NVMe-oF host configuration for ESXi 8.x with ONTAP" (controller names, `uuid.` ids, HPP path config).
- Dell KB 000213232 (PowerMax NVMe eui example); Dell Unisphere for PowerMax 10.2 REST changelog.
- StorageReview, "Dell PowerMaxOS 10.5 … NVMe/TCP" (10.5 NVMe/TCP support).
- govmomi `vim25/types` (HostNvmeTopology, HostNvmeController, HostNvmeNamespace, HostTcpHba).
- ONTAP REST `/api/storage/namespaces`, `/api/protocols/nvme/subsystems` (existing ONTAP namespace link).
