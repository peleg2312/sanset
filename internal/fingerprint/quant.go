package fingerprint

import "math"

// One byte per value; 0 means "no data".
//
//   IOPS:      log2(1+iops), 12 steps per doubling (6% steps, quantization
//              noise ~1.7%, far under hour-to-hour noise); up to ~2M IOPS.
//   sizes:     log2(KB) from -1 (0.5 KB) to 12 (4 MB), 19 steps per doubling.
//   fractions: 0..1 in 254 steps.

const (
	iopsSteps = 12.0
	szMin     = -1.0
	szSteps   = 19.0
)

func clampQ(v float64) uint8 {
	if v < 1 {
		return 1
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func qIOPS(x float64) uint8 {
	if math.IsNaN(x) || x < 0 || math.IsInf(x, 0) {
		return 0
	}
	return clampQ(1 + math.Round(math.Log2(1+x)*iopsSteps))
}

// Decoding tables (decoding was most of a run's time).
var (
	iopsLUT [256]float64
	fracLUT [256]float64
	szLUT   [256]float64 // log2 KB
	kbLUT   [256]float64 // KB
)

func init() {
	iopsLUT[0], fracLUT[0], szLUT[0], kbLUT[0] = math.NaN(), math.NaN(), math.NaN(), math.NaN()
	for q := 1; q < 256; q++ {
		iopsLUT[q] = math.Exp2(float64(q-1)/iopsSteps) - 1
		fracLUT[q] = float64(q-1) / 254
		szLUT[q] = szMin + float64(q-1)/szSteps
		kbLUT[q] = math.Exp2(szLUT[q])
	}
}

func dIOPS(q uint8) float64 { return iopsLUT[q] }

func isFrac(f int) bool { return f == BWFrac || f == BRand || f == BUnred }

func qBlock(f int, x float64) uint8 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return 0
	}
	if isFrac(f) {
		return clampQ(1 + math.Round(math.Max(0, math.Min(1, x))*254))
	}
	return clampQ(1 + math.Round((x-szMin)*szSteps))
}

func dBlock(f int, q uint8) float64 {
	if isFrac(f) {
		return fracLUT[q]
	}
	return szLUT[q]
}
