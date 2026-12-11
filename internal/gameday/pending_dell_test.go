package gameday

// pendingDell: the catalogue rules (catalogue_rules_test.go) the PowerMax and PowerFlex cases
// do not keep yet. Their agent empties it as it rewrites them; one line per scenario.
var pendingDell = map[string][]string{
	"the-ceiling":        {ruleRoot},
	"rebuild":            {ruleRoot},
	"pm-greedy-device":   {ruleSums},
	"pm-loud-front":      {ruleSums},
	"pm-cold-reads":      {rulePeak, ruleSums},
	"pm-full-cache":      {rulePeak, ruleRoot},
	"pf-one-loud-volume": {ruleSums},
	"pf-moving-day":      {ruleRoot},
	"pf-mirror":          {rulePeak, ruleRoot, ruleTicket},
}
