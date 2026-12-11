package gameday

// pendingNetApp: the catalogue rules (catalogue_rules_test.go) the NetApp cases (Platforms has netapp)
// do not keep yet. Their agent empties it as it rewrites them; one line per scenario.
var pendingNetApp = map[string][]string{
	"quiet-throttle":       {ruleRoot},
	"crooked-writes":       {ruleRoot},
	"wrong-side":           {ruleRoot},
	"chatterbox":           {ruleHeadroom},
	"waiting-room":         {ruleLiteral, ruleRoot},
	"weak-link":            {ruleRoot},
	"night-shift-overtime": {ruleHeadroom, ruleRoot},
	"static-on-the-line":   {ruleLiteral, ruleRoot},
}
