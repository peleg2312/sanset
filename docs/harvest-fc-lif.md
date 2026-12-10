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
    - ^current-node      => home_node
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
  - ^state => state
export_options:
  instance_keys:
    - lif
    - svm
  instance_labels:
    - wwpn
    - home_node
    - home_port
    - state
```
