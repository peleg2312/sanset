package gameday

// pendingHostFabric: the catalogue rules (catalogue_rules_test.go) the host, fabric and UCS cases
// do not keep yet. Their agent empties it as it rewrites them; one line per scenario.
var pendingHostFabric = map[string][]string{
	"narrow-pipe":   {ruleRoot},
	"one-leg-short": {ruleRoot},
	"ghost-path":    {ruleRoot},
	"one-lane-road": {ruleRoot},
	"queue-jam":     {ruleRoot},
	"starved-cpu":   {ruleRoot},
	"dirty-fibre":   {ruleRoot},
	"queue-full":    {ruleRoot},
	"one-eye-shut":  {ruleRoot},
	"lost-credits":  {ruleRoot},
	"narrow-door":   {ruleRoot},
}
