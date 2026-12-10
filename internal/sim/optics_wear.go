package sim

// Slow wear for the optics forecast (docs/optics.md, Forecast): about one
// switch port in 300 loses Rx light steadily, 0.1 dB a day through a 40-day
// cycle (the optic "replaced" at the start of each), and about one in 400
// has CRC errors that grow day by day through the same cycle. Days count
// from the Unix epoch, so the history in VictoriaMetrics agrees from run to
// run and the trend is there after a few weeks of sansim (or a metrics-load).

const wearCycleDays = 40

func wearDay(now int64) float64 {
	return float64(now%(wearCycleDays*86400)) / 86400
}

// opticWear is how many dB the port's Rx light has lost by now.
func opticWear(key string, now int64) float64 {
	if fnvIdx(key+"wear", 300) != 1 {
		return 0
	}
	return 0.1 * wearDay(now)
}

// crcRise is the port's cumulative CRC errors from its growing fault: 60·d²
// a day on day d of the cycle (the counter starts again with each cycle, as
// after a cleaned fibre and a cleared counter).
func crcRise(key string, now int64) int64 {
	if fnvIdx(key+"crc", 400) != 2 {
		return 0
	}
	d := wearDay(now)
	return int64(20 * d * d * d)
}
