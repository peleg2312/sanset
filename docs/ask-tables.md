# Ask: live tables and charts

Ask SANset answers list questions with the real list, and history questions with a chart of the real numbers.

| Question | Becomes |
| --- | --- |
| VMs on array 000197900123 slower than 10 ms | `/api/vms?array=000197900123&minlat=10` |
| orphan LUNs over 1 TB on ONTAP cluster na-c01 | `/api/luns?kind=orphan&mingb=1024&array=na-c01&sort=-size` |
| PVCs in namespace etl | `/api/ocp/pvs?ns=etl` |
| write latency of SG_X last 7 days | `max by (array, id) (sanset_powermax_storage_group_write_response_time{array="…",id="SG_X"})` over 7 d |

How it works (`internal/api/asklist.go`, `metricq.go`):

- **Lists.** With a model, one forced tool call (`compile_question`, JSON schema) picks the list and its filters.
  Without one, a keyword parser does (`planList`). Either way SANset checks every filter against the list's own
  whitelist (`listSpecs`: name, enum values, numbers, flags). An unknown filter or a bad value is refused, and the
  question goes to the normal answer path instead. SANset runs the list once for the row count; the UI then
  draws the same paged, server-sorted table as the list page, with **Open as list** (the page with the same
  filters in the URL) and **Pin to Home**.
- **New list filters** (also on the pages and the MCP tools): VM list `array` (a path reaches a LUN on that
  PowerMax array, NetApp cluster or PowerFlex system) and `minlat` (write latency now, ms; needs metrics);
  LUN list `mingb` and `kind=orphan` (unused or no host).
- **Charts.** The model (or `planChart`, which finds the VM, storage group, PowerFlex volume or NetApp volume with
  search) writes MetricsQL. `checkQuery` accepts only metrics and labels from `metricCatalogue` and read functions
  (no `@`, no `__name__` matchers). Limits: 30 days, about 300 points, at most 200 series (checked with a
  one-point query first), 8 drawn, 2 such queries at a time. The answer's numbers (peak, latest) come from the
  query result; the query is shown under the chart.
- **My lists.** Pinned tables live in the browser's localStorage (`sanset.mylists`) and show on Home with a
  live count.
- MCP: `query_metrics` (same checks and limits; no query returns the catalogue).

## Assumptions to check on site
- Harvest label names `cluster`, `svm`, `volume`, `lun`, `node` on `lun_*`/`volume_*`; `aggr` on `aggr_space_*`.
- `sanset_capacity_*` labels `platform`, `array`, `pool`; MDS port series `instance`, `fabric`, `port`.
