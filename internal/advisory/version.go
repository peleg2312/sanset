// Package advisory is SANset's offline advisory, bug-scrub and end-of-life
// pack: a signed file of vendor advisories, release-note bugs and end-of-
// support dates, matched against the versions SANset polls (docs/advisories.md).
package advisory

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// token is one part of a version: a number or a word ("P", "c", "rc").
type token struct {
	num   int64
	word  string
	isNum bool
}

var reUpdate = regexp.MustCompile(`(?i)\s*(?:update|u)\s*(\d+)`)

// tokens splits a version into numbers and words: "9.14.1P3" -> 9 14 1 P 3,
// "8.4(2c)" -> 8 4 2 c, ESXi "8.0 Update 2" or "8.0U2" -> 8 0 2.
// A leading "v" or a product word ("NX-OS", "PowerMaxOS") is dropped.
func tokens(v string) []token {
	v = strings.TrimSpace(v)
	// Drop a leading product word: everything up to the first digit.
	if i := strings.IndexFunc(v, unicode.IsDigit); i > 0 {
		v = v[i:]
	}
	v = reUpdate.ReplaceAllString(v, ".$1")
	var out []token
	var cur strings.Builder
	curNum := false
	flush := func() {
		if cur.Len() == 0 {
			return
		}
		s := cur.String()
		if curNum {
			n, _ := strconv.ParseInt(strings.TrimLeft(s, "0")+"0", 10, 64)
			out = append(out, token{num: n / 10, isNum: true})
		} else {
			out = append(out, token{word: strings.ToLower(s)})
		}
		cur.Reset()
	}
	for _, r := range v {
		switch {
		case unicode.IsDigit(r):
			if !curNum {
				flush()
			}
			curNum = true
			cur.WriteRune(r)
		case unicode.IsLetter(r):
			if curNum {
				flush()
			}
			curNum = false
			cur.WriteRune(r)
		default:
			flush()
			curNum = false
		}
	}
	flush()
	return out
}

// Compare orders two versions of the same product: -1, 0 or 1.
// Numbers compare as numbers, words as text; a version that stops earlier is
// older ("9.14.1" < "9.14.1P3", "8.4(2)" < "8.4(2c)"), except that a word
// such as "rc" or "beta" right after the shared part makes it older.
func Compare(a, b string) int {
	ta, tb := tokens(a), tokens(b)
	for i := 0; i < len(ta) && i < len(tb); i++ {
		x, y := ta[i], tb[i]
		switch {
		case x.isNum && y.isNum:
			if x.num != y.num {
				if x.num < y.num {
					return -1
				}
				return 1
			}
		case !x.isNum && !y.isNum:
			if c := strings.Compare(x.word, y.word); c != 0 {
				return c
			}
		case x.isNum: // 9.14.1.2 vs 9.14.1P2: the dotted number is a later build
			return 1
		default:
			return -1
		}
	}
	switch {
	case len(ta) == len(tb):
		return 0
	case len(ta) > len(tb):
		if pre(ta[len(tb)]) {
			return -1
		}
		return 1
	default:
		if pre(tb[len(ta)]) {
			return 1
		}
		return -1
	}
}

// pre: a word that marks a pre-release. A lone "b" is not one: it is a
// patch letter in NX-OS 8.4(2b) and ESXi 8.0U3b, both later than 8.4(2) and 8.0U3.
func pre(t token) bool {
	return !t.isNum && (t.word == "rc" || t.word == "beta" || t.word == "alpha")
}

// HasPrefix says if version v starts with prefix p, part by part
// ("9.14.1P3" has prefix "9.14", "9.141" has not).
func HasPrefix(v, p string) bool {
	tv, tp := tokens(v), tokens(p)
	if len(tp) == 0 || len(tp) > len(tv) {
		return false
	}
	for i := range tp {
		if tv[i] != tp[i] {
			return false
		}
	}
	return true
}

// Valid says if s looks like a version (has a number).
func Valid(s string) bool {
	for _, t := range tokens(s) {
		if t.isNum {
			return true
		}
	}
	return false
}
