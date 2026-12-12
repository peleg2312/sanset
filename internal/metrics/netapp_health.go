package metrics

// Harvest's Health plugin writes health_<object>_alerts (health_ha_alerts,
// health_disk_alerts, ...): they live where Harvest writes, like its other
// series (docs/netapp-health.md).
func init() { harvestPrefixes = append(harvestPrefixes, "health_") }
