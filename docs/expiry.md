# End dates: certificates, licences, contracts

SANset warns before something it depends on ends:

- **Source certificates**: the collector records the TLS certificate's end (`NotAfter`) of every source it reads,
  from the handshake every call makes anyway (no extra call), and exports
  `sanset_source_cert_expiry_timestamp{source,instance}` (unix seconds).
- **SANset's own certificates**: k3s (API server, cluster CA, kubelet), the upgrade agent, vmauth (below).
- **SANset's own HTTPS certificate**: `api.tls.cert_file`, when the api serves HTTPS itself. A certificate on an
  ingress in front of SANset: add it to `api.cluster_certs.watch` (below).
- **Licences and support contracts**: Settings > End dates (`api.expiries` in config.yaml: `name`, `kind`
  licence | support | certificate | other, `ends` YYYY-MM-DD, `note`).

Levels: 60 days note, 30 days warning, 7 days (or ended) critical.

Where: Sources page (cert days under each source's version; the **End dates** table, `/sources#expiries`),
Home (30 days and under as open problems, 60-day notes under Inventory risks), the brief ("Ending within
30 days"; critical ones in To do), `GET /api/expiries[?all=1]`, MCP `expiries`. Grafana rules in the pack:
`SansetSourceCertExpiring` (under 30 days, warning) and `SansetSourceCertExpiryCritical` (under 7 days).

## SANset's own certificates (k3s, agent, metrics)

SANset runs on k3s, whose own certificates are its blind spot: k3s issues its client and server certificates
for **12 months** and renews them **only when k3s starts** within 120 days of the end (90 days before
v1.33.1+k3s1). A cluster that is never restarted for a year has an expired API server certificate: kubectl,
the pods' service accounts and Helm stop working, and so does SANset. The k3s CA lasts 10 years and is never
renewed by itself.

So the api reads, read-only and at most once an hour, the end of every certificate it can see:

| `kind` | `name` | How it is read |
|---|---|---|
| `k3s` | `kube-apiserver` | TLS handshake to the in-cluster API address (`KUBERNETES_SERVICE_HOST`) |
| `k3s` | `cluster-ca` | the service account's `ca.crt` (k3s' server CA; the earliest certificate in the file) |
| `k3s` | `kubelet <node IP>` | TLS handshake to its node's kubelet, `HOST_IP:10250` |
| `agent` | `upgrade-agent <node IP>` | TLS handshake to its node's upgrade agent (9440), when upgrades are on |
| `metrics` | `vmauth` | TLS handshake to `api.vmauth_url` when it is https |
| `sanset` | `sanset-https` | `api.tls.cert_file` |
| `ingress` | the entry's name | `api.cluster_certs.watch` (`name`, `address` host:port), e.g. the ingress or load balancer in front of SANset |

A handshake sends nothing after it, so the certificate is read without checking it (an expired one is what we
look for). Each api pod reads its own node's kubelet and agent, so the three pods together cover all three nodes.
Exported on the api's `/metrics` as `sanset_cert_expiry_timestamp_seconds{kind,name}` (unix seconds) and listed
with the other end dates: Sources > End dates (kind "certificate (k3s)" and so on), Home (30 days and under as an
open problem), the brief and MCP `expiries`. One that cannot be read is named on the End dates error line.
Grafana rules: `SansetOwnCertExpiring` (under 30 days, warning) and `SansetOwnCertExpiryCritical` (under 7 days).
`api.cluster_certs.off: true` stops the reads.

**SANset never renews a certificate.** To renew the k3s certificates, on each node in turn (wait for the node to be
Ready before the next):

```
sudo k3s certificate check --output table      # what ends when (k3s v1.32+)
sudo systemctl restart k3s                     # renews those within 120 days of the end (the simple way)
# or new keys and certificates now, whatever their dates:
sudo systemctl stop k3s
sudo k3s certificate rotate                    # all; or --service api-server,kubelet,...
sudo systemctl start k3s
```

Then copy the new `/etc/rancher/k3s/k3s.yaml` to wherever an admin kubeconfig is kept. The CA (10 years):
`k3s certificate rotate-ca` (see the k3s docs; disruptive unless cross-signed). The upgrade agent issues itself a
new certificate 30 days before its end and when the CA changes (docs/upgrades.md "Agent security"). An upgrade that
carries a newer k3s restarts k3s on every node, which renews the certificates too.

## Assumptions to check on site

- Sources behind a TLS-terminating proxy show the proxy's certificate (that is the one SANset depends on).
- With `insecure_skip_verify` the end date is still read (the handshake still presents the certificate).
- Harvest reads ONTAP itself: ONTAP certificates are not seen by SANset; list them by hand if needed.
- The api pods can reach their node's kubelet (10250) and upgrade agent (9440); with firewalld this is the pod
  network rule `./install.sh agent` adds for 9440, and k3s' own for 10250. If not, the End dates error line says so.
- `/metrics` is open to vmagent without sign-in: the metric names node IPs and the watched ingress names.

## Demo and simulator

Demo: the k3s API server certificate and the kubelet's end in 25 days (k3s not restarted for 11 months); every source on HTTPS, `ucs-central`'s certificate ends in 20 days; a SnapMirror licence ends in 5 days and a
ProSupport contract in 52. sansim: UCS Central's certificate ends 20 days after it starts.
