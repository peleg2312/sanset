package topology

// Smart-zoning and fcalias checks (zones_smart.go writes their rows).
func init() {
	Checks = append(Checks,
		Check{ID: "zone_smart_no_role", Area: "zoning", Severity: "warn", needs: "smart",
			Title: "Smart zone member with no role",
			Why: "With smart zoning on, a member given no role (init or target) acts as both: every host HBA in the zone is zoned to every other, " +
				"which is what smart zoning was meant to stop (resets and RSCNs between hosts, extra TCAM entries).",
			Fix: "Give the member its role in the zone (member pwwn/device-alias/fcalias ... init or target) and commit.",
			sql: `SELECT object, detail, refs FROM zonesmart_rows WHERE check_id = 'zone_smart_no_role'`},
		Check{ID: "zone_smart_role_wrong", Area: "zoning", Severity: "warn", needs: "zones",
			Title: "Smart zone role does not match the device",
			Why:   "A host HBA tagged target, or an array port tagged init, is zoned the wrong way round: the host does not reach the array through this zone.",
			Fix:   "Swap the role on that member (host HBAs init, array ports target) and commit.",
			sql:   `SELECT object, detail, refs FROM zonesmart_rows WHERE check_id = 'zone_smart_role_wrong'`},
		Check{ID: "zone_smart_off", Area: "zoning", Severity: "warn", needs: "smart",
			Title: "Smart zoning off on a VSAN that needs it",
			Why: "The VSAN's zones give init/target roles, or hold several hosts in one zone, but smart zoning is off on the VSAN: the roles are ignored " +
				"and every member is zoned to every other.",
			Fix: "Turn smart zoning on for the VSAN (zone smart-zoning enable vsan N) in a change window, or split the multi-host zones.",
			sql: `SELECT object, detail, refs FROM zonesmart_rows WHERE check_id = 'zone_smart_off'`},
		Check{ID: "fcalias_unused", Area: "zoning", Severity: "info", needs: "fcalias",
			Title: "fcalias in no active zone",
			Why:   "An fcalias no active zone uses is left over from a removed host or array port: the next change may zone the wrong device by its old name.",
			Fix:   "Check with the owner, then delete the fcalias.",
			sql:   `SELECT object, detail, refs FROM zonesmart_rows WHERE check_id = 'fcalias_unused'`},
		Check{ID: "fcalias_dead_member", Area: "zoning", Severity: "warn", needs: "fcalias",
			Title: "fcalias pWWN logged in nowhere",
			Why:   "The fcalias names a pWWN no polled switch sees (no FLOGI or FDISC): a replaced HBA or array port, so the zones using the fcalias miss the new one.",
			Fix:   "Replace the pWWN in the fcalias with the device's current one, or remove it.",
			sql:   `SELECT object, detail, refs FROM zonesmart_rows WHERE check_id = 'fcalias_dead_member'`},
		Check{ID: "fcalias_empty", Area: "zoning", Severity: "info", needs: "fcalias",
			Title: "Empty fcalias",
			Why:   "An fcalias with no member zones nothing: a zone that relies on it is missing a device.",
			Fix:   "Add the member it was meant for, or delete it.",
			sql:   `SELECT object, detail, refs FROM zonesmart_rows WHERE check_id = 'fcalias_empty'`},
	)
}
