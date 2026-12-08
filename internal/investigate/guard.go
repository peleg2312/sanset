package investigate

// The guardrail, minimal version: every number and every object name in a
// report sentence must appear in the evidence (tool answers and the
// context pack). A fuller package (internal/aiguard) may replace Check; keep
// the signature.

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var (
	reNum      = regexp.MustCompile(`(?:^|[^\w.:/-])(\d{1,3}(?:,\d{3})+|\d+(?:\.\d+)?)\s*(k\b|K\b|ms\b|%|x\b|×|iops\b|IOPS\b|MB/s|GB\b|TB\b|TiB\b|GiB\b|days?\b|hours?\b|h\b|min\b|minutes?\b|s\b)?`)
	reEvNum    = regexp.MustCompile(`-?\d+(?:\.\d+)?(?:[eE][-+]?\d+)?`)
	reRef      = regexp.MustCompile(`\b[PT]\d{1,3}\b`)
	reClock    = regexp.MustCompile(`^\d{1,2}:\d\d$`)
	reTokenSep = regexp.MustCompile(`[\s,;()\[\]{}"'` + "`" + `]+`)
)

// Check returns the sentences of report that name a number or an object
// found in no evidence text. A number counts as found when an evidence
// number rounds to it (11.93 supports "11.9" and "12"); a name when it is
// in an evidence text (case ignored). Small counts without a unit (1 to
// 10) and evidence ids (P1, T3) are not checked.
func Check(report string, evidence []string) []Unsupported {
	joined := strings.ToLower(strings.Join(evidence, "\n"))
	nums := evidenceNumbers(evidence)
	var out []Unsupported
	for _, sent := range splitSentences(report) {
		u := Unsupported{Sentence: sent}
		for _, n := range sentenceNumbers(sent) {
			if !numberIn(n, nums, joined) {
				u.Numbers = append(u.Numbers, n.text)
			}
		}
		for _, name := range objectNames(sent) {
			if !strings.Contains(joined, strings.ToLower(name)) {
				u.Names = append(u.Names, name)
			}
		}
		if len(u.Numbers) > 0 || len(u.Names) > 0 {
			out = append(out, u)
		}
	}
	return out
}

func splitSentences(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		// Split on ". " but not inside numbers (11.9) or names (naa.6000).
		start := 0
		for i := 0; i < len(line); i++ {
			c := line[i]
			if (c == '.' || c == '!' || c == '?') && (i+1 == len(line) || line[i+1] == ' ') {
				if t := strings.TrimSpace(line[start : i+1]); t != "" {
					out = append(out, t)
				}
				start = i + 1
			}
		}
		if t := strings.TrimSpace(line[start:]); t != "" && strings.Trim(t, "-*#> ") != "" {
			out = append(out, t)
		}
	}
	return out
}

type num struct {
	text  string
	v     float64
	dec   int  // decimals written
	k     bool // 51.0k
	count bool // no unit: may be a plain count
}

func sentenceNumbers(s string) []num {
	// Blank out names, clock times and evidence ids first: their digits are not numbers.
	var kept []string
	for _, tok := range reTokenSep.Split(s, -1) {
		bare := strings.Trim(tok, ".:!?*")
		if reRef.MatchString(bare) && len(bare) <= 4 || reClock.MatchString(bare) || isName(bare) {
			continue
		}
		kept = append(kept, tok)
	}
	var out []num
	for _, m := range reNum.FindAllStringSubmatch(" "+strings.Join(kept, " "), -1) {
		t := strings.ReplaceAll(m[1], ",", "")
		v, err := strconv.ParseFloat(t, 64)
		if err != nil {
			continue
		}
		n := num{text: strings.TrimSpace(m[1] + " " + m[2]), v: v, k: m[2] == "k" || m[2] == "K", count: m[2] == ""}
		if n.count || n.k || m[2] == "%" || m[2] == "x" || m[2] == "×" {
			n.text = m[1] + m[2]
		}
		if i := strings.IndexByte(t, '.'); i >= 0 {
			n.dec = len(t) - i - 1
		}
		if n.count && n.dec == 0 && v <= 10 {
			continue
		}
		out = append(out, n)
	}
	return out
}

func evidenceNumbers(evidence []string) []float64 {
	var out []float64
	for _, e := range evidence {
		for _, m := range reEvNum.FindAllString(e, -1) {
			if v, err := strconv.ParseFloat(m, 64); err == nil {
				out = append(out, math.Abs(v))
			}
		}
	}
	return out
}

func numberIn(n num, ev []float64, joined string) bool {
	if strings.Contains(joined, strings.ToLower(n.text)) && len(n.text) > 2 {
		return true
	}
	scale := math.Pow(10, float64(n.dec))
	target := n.v
	if n.k {
		target *= 1000
		scale /= 1000
	}
	for _, e := range ev {
		if math.Abs(e-target) < 1e-9 || math.Round(e*scale) == math.Round(target*scale) {
			return true
		}
		// Ratios and percentages are often written from a fraction (0.92 -> 92%).
		if !n.k && n.dec == 0 && e < 1 && e > 0 && math.Round(e*100) == target {
			return true
		}
	}
	return false
}

// isName says whether a token looks like an object name: it has a digit
// next to letters (esx-r01-08, FA-4D, fc1/3, naa.6000...), an underscore
// (SG_ORA_PROD), or is upper case with a hyphen (PROD-ORA).
func isName(tok string) bool {
	if len(tok) < 3 {
		return false
	}
	letters, digits, upper, lower := 0, 0, 0, 0
	for _, r := range tok {
		switch {
		case unicode.IsDigit(r):
			digits++
		case unicode.IsLetter(r):
			letters++
			if unicode.IsUpper(r) {
				upper++
			} else {
				lower++
			}
		}
	}
	if letters == 0 {
		return false
	}
	switch {
	case strings.Contains(tok, "_"):
		return true
	case digits > 0:
		// 12ms, 3.2x, 51.0k, 92%: a number with a unit, not a name.
		return !reNumUnit.MatchString(tok)
	case strings.Contains(tok, "-") && lower == 0 && upper >= 3:
		return true
	}
	return false
}

var reNumUnit = regexp.MustCompile(`^[x×~]?\d+(?:\.\d+)?(?:k|K|ms|%|x|×|h|d|s|m|min|iops|IOPS|GB|TB|TiB|GiB|MB|MB/s|nd|rd|st|th)?$`)

func objectNames(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, tok := range reTokenSep.Split(s, -1) {
		tok = strings.Trim(tok, ".:!?*")
		if reRef.MatchString(tok) && len(tok) <= 4 {
			continue
		}
		if !isName(tok) && !reClock.MatchString(tok) {
			continue
		}
		if !seen[tok] {
			seen[tok] = true
			out = append(out, tok)
		}
	}
	return out
}
