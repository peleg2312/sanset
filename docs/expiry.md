# End dates: certificates, licences, contracts

SANset warns before something it depends on ends:

- **Source certificates**: the collector records the TLS certificate's end (`NotAfter`) of every source it reads,
  from the handshake every call makes anyway (no extra call), and exports
  `sanset_source_cert_expiry_timestamp{source,instance}` (unix seconds).
- **SANset's own HTTPS certificate**: `api.tls.cert_file`, when the api serves HTTPS itself. A certificate on an
  ingress in front of SANset is not visible to it; list it by hand.
- **Licences and support contracts**: Settings > End dates (`api.expiries` in config.yaml: `name`, `kind`
  licence | support | certificate | other, `ends` YYYY-MM-DD, `note`).

Levels: 60 days note, 30 days warning, 7 days (or ended) critical.

Where: Sources page (cert days under each source's version; the **End dates** table, `/sources#expiries`),
Home (30 days and under as open problems, 60-day notes under Inventory risks), the brief ("Ending within
30 days"; critical ones in To do), `GET /api/expiries[?all=1]`, MCP `expiries`. Grafana rules in the pack:
`SansetSourceCertExpiring` (under 30 days, warning) and `SansetSourceCertExpiryCritical` (under 7 days).

## Assumptions to check on site

- Sources behind a TLS-terminating proxy show the proxy's certificate (that is the one SANset depends on).
- With `insecure_skip_verify` the end date is still read (the handshake still presents the certificate).
- Harvest reads ONTAP itself: ONTAP certificates are not seen by SANset; list them by hand if needed.

## Demo and simulator

Demo: every source on HTTPS, `ucs-central`'s certificate ends in 20 days; a SnapMirror licence ends in 5 days and a
ProSupport contract in 52. sansim: UCS Central's certificate ends 20 days after it starts.
