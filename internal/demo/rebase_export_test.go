package demo

// RebaseCols lists the columns Rebase moves, as table.column (for TestRebase).
func RebaseCols() []string {
	var out []string
	for _, c := range rebaseCols {
		out = append(out, c.Table+"."+c.Col)
	}
	return out
}
