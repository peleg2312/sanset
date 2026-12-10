# Add NetApp FC LIF WWPNs to your Harvest (for SANset)

Stock Harvest never exports the WWPN of an FC LIF, so SANset cannot show NetApp
front-end ports or match them to MDS ports. Add one small template to Harvest.

1. Find which collector your poller uses: in harvest.yml, under the poller,
   `collectors:` says `Zapi` or `Rest` (or both).
2. Copy the matching file:
   - ZAPI: `sanset_fc_lif_zapi.yaml` -> `<harvest>/conf/zapi/cdot/9.8.0/sanset_fc_lif.yaml`
   - REST: `sanset_fc_lif_rest.yaml` -> `<harvest>/conf/rest/9.10.0/sanset_fc_lif.yaml`
3. Add it to the object list without touching default.yaml. Create (or add to)
   `<harvest>/conf/zapi/custom.yaml` (or `conf/rest/custom.yaml`):

       objects:
         FcLif: sanset_fc_lif.yaml

4. Restart the pollers: `bin/harvest restart` (container: restart it).
5. Check: `bin/harvest zapi --poller <poller> show data --api fcp-interface-get-iter`
   (ZAPI) prints port-name values; after the next hourly poll
   `fc_lif_labels` appears in VictoriaMetrics with a `wwpn` label.
   Then SANset's next NetApp read (within 10 minutes) shows the FC LIFs.

## ZAPI template

```yaml
# SANset: NetApp FC LIF WWPNs for a Harvest poller that uses the ZAPI collector.
# Put at: <harvest>/conf/zapi/cdot/9.8.0/sanset_fc_lif.yaml
# Exports fc_lif_labels{svm,lif,wwpn,home_node,home_port}.
name:       FcLif
query:      fcp-interface-get-iter
object:     fc_lif

counters:
  fcp-interface-info:
    - ^^interface-name   => lif
    - ^^vserver          => svm
    - ^port-name         => wwpn
    - ^current-node      => home_node   # ZAPI lists the current node only; SANset reads it as such
    - ^current-port      => home_port

collect_only_labels: true

export_options:
  instance_keys:
    - lif
    - svm
  instance_labels:
    - wwpn
    - home_node
    - home_port
```

## REST template

```yaml
# SANset: NetApp FC LIF WWPNs for a Harvest poller that uses the REST collector.
# Put at: <harvest>/conf/rest/9.10.0/sanset_fc_lif.yaml
name: FcLif
query: api/network/fc/interfaces
object: fc_lif
counters:
  - ^^uuid => uuid
  - ^name => lif
  - ^svm.name => svm
  - ^wwpn => wwpn
  - ^location.home_node.name => home_node
  - ^location.home_port.name => home_port
  - ^location.node.name => node
  - ^location.port.name => port
  - ^state => state
export_options:
  instance_keys:
    - lif
    - svm
  instance_labels:
    - wwpn
    - home_node
    - home_port
    - node
    - port
    - state
```

## LUN performance with ZapiPerf (or RestPerf)

SANset reads LUN numbers from Harvest's `Lun` perf object. Any one of these
names is enough: `lun_total_ops` (Harvest 25.11 and later), else
`lun_read_ops` + `lun_write_ops`; latency `lun_avg_read_latency` and
`lun_avg_write_latency` (RestPerf 22.02 to 22.08: `lun_average_*`); throughput
`lun_read_data` and `lun_write_data`. Labels `cluster`, `svm` (or `vserver`),
`volume`, `lun` (name or `/vol/<vol>/<lun>` path). ZapiPerf and RestPerf name
them the same (checked in Harvest's `conf/zapiperf/cdot/9.8.0/lun.yaml` and
`conf/restperf/9.12.0/lun.yaml`).

The `Lun` object is on in the default.yaml of the newest Harvest for both
ZapiPerf and RestPerf. Older releases may not have it (RestPerf had no `Lun`
before 23.x): if SANset says "no LUN performance ... its ZapiPerf Lun object is
off or failing", turn it on. Create or add to `<harvest>/conf/zapiperf/custom.yaml`
(and `<harvest>/conf/restperf/custom.yaml` for RestPerf):

    objects:
      Lun: lun.yaml

Restart the pollers (`bin/harvest restart`). After a few minutes
`lun_read_ops` appears in VictoriaMetrics; SANset's next hourly NetApp read
clears the note.

## LUN performance with RestPerf and KeyPerf (Rest, RestPerf, KeyPerf, Zapi pollers)

KeyPerf's `Lun` object (`conf/keyperf/9.15.0/lun.yaml`) exports the same names
SANset reads: `lun_read_ops`, `lun_write_ops`, `lun_total_ops`,
`lun_avg_read_latency`, `lun_avg_write_latency`, `lun_read_data`,
`lun_write_data`, labels `svm`, `volume`, `lun`. Nothing to change in SANset.

Harvest gives each object to the FIRST perf collector in a poller's
`collectors:` list (ZapiPerf, RestPerf, KeyPerf and StatPerf exclude each
other per object). With `collectors: [Rest, RestPerf, KeyPerf, Zapi]` the `Lun`
object is RestPerf's only; KeyPerf does not take it over when RestPerf fails.
RestPerf's Lun template is for ONTAP 9.12 and later, KeyPerf's for 9.15 and later.

If SANset says "no LUN performance ... its RestPerf Lun object is off or
failing":

1. Check the poller log for `object=Lun` errors (`bin/harvest status`, then the
   poller's log file), and `metadata_collector_instances{object="Lun"}` in
   VictoriaMetrics.
2. Cluster on ONTAP older than 9.12, or RestPerf Lun failing: put ZapiPerf
   first for that poller, e.g.
   `collectors: [Rest, ZapiPerf, RestPerf, KeyPerf, Zapi]`
   (ZapiPerf works on every ONTAP that still answers ZAPI).
3. ONTAP 9.15 or later and you prefer KeyPerf: put KeyPerf before RestPerf:
   `collectors: [Rest, KeyPerf, RestPerf, Zapi]`.
4. Restart the poller (`bin/harvest restart <poller>`). `lun_read_ops` appears
   within minutes; SANset's next hourly NetApp read clears the note.

FC LIF WWPNs: use the REST template (`sanset_fc_lif_rest.yaml`), since these
pollers run Rest.
