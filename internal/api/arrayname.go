package api

// arrayName is a PowerMax serial as people read it: "PowerMax 000120000560",
// the full serial (Gilad 2026-12-08: no "…0560"). Other names pass through.
func arrayName(a string) string {
	if len(a) >= 9 && isDigits(a) {
		return "PowerMax " + a
	}
	return a
}
