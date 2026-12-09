package mds

// unreachable: the switch cannot be asked at all (connection refused, host
// not found, certificate not trusted, sign-in refused, no NX-API, busy).
// Asking the hourly commands one by one cannot help: it only sent every
// command again to a switch that answers none, and logged "joined inventory
// call failed, asking one by one" before the real error. A timeout is not
// unreachable: a slow switch answers single commands (docs/mds.md).
// One rule with the transport's (Hopeless) and the collector's (splitHelps).
func unreachable(err error) bool {
	return err != nil && (Hopeless(err) || !splitHelps(err))
}
