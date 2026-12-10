// Package serial resolves a PowerMax array serial a source wrote short
// ("0001", "197900123": the last digits, or without leading zeros) to the
// 12-digit serial Unisphere reports. Padding with zeros is wrong ("0001" is
// not "000000000001"); the only safe way is to look it up among the serials
// already known, and only when exactly one ends the same way.
package serial

import "strings"

// MinShort is the fewest digits a short serial may have to be matched (the
// last 4 digits people and some tools print).
const MinShort = 4

// Result says how Resolve found the serial.
type Result int

const (
	NotSerial Result = iota // not all digits, or too short or long
	Full                    // 12 digits, as given
	Matched                 // one known serial ends with it
	Ambiguous               // more than one known serial ends with it
	Unknown                 // no known serial ends with it
)

func digits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// Resolve returns the 12-digit serial for s. known are the full serials
// (Unisphere's symmetrixId and the serial inside PowerMax NAAs). When the
// result is not Full or Matched the returned serial is "".
func Resolve(s string, known []string) (string, Result) {
	s = strings.TrimSpace(s)
	if !digits(s) || len(s) < MinShort || len(s) > 12 {
		return "", NotSerial
	}
	if len(s) == 12 {
		return s, Full
	}
	// A serial written without its leading zeros ("197900123") can be
	// compared by its trimmed form too: both ends are plain suffixes.
	hit := ""
	n := 0
	seen := map[string]bool{}
	for _, k := range known {
		if len(k) != 12 || seen[k] || !strings.HasSuffix(k, s) {
			continue
		}
		seen[k] = true
		hit = k
		n++
	}
	switch n {
	case 0:
		return "", Unknown
	case 1:
		return hit, Matched
	}
	return "", Ambiguous
}

// Why is one line for a serial that did not resolve.
func Why(s string, r Result) string {
	switch r {
	case Ambiguous:
		return "array serial " + s + " fits more than one array SANset reads: not guessed"
	case Unknown:
		return "array serial " + s + " is short and no array SANset reads ends with it"
	}
	return ""
}
