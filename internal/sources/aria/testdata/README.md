Synthetic fixtures shaped after the Suite API documentation (stat-query, resources list).
They are not recordings. Replace them with sanitized recordings from a real instance (captured with curl, hosts and names scrubbed)
once the probe has run against a real Aria instance.

`adapters_page*.json` are vCenter adapter instances (resourceKind "VMwareAdapter Instance") with their
`VCURL` and `VMEntityVCID` identifiers; the VMs in `resources_page*.json` carry `VMEntityVCID` and
`VMEntityObjectID`. vm-1 and vm-2 share the name app01 in two vCenters; vm-3's vCenter has no adapter.
