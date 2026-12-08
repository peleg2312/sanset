package upgrade

import (
	"fmt"
	"strconv"
	"strings"
)

// Version is a release version vMAJOR.MINOR.PATCH with an optional
// -prerelease. Build metadata (+...) is ignored.
type Version struct {
	Major, Minor, Patch int
	Pre                 string
}

func (v Version) String() string {
	s := fmt.Sprintf("v%d.%d.%d", v.Major, v.Minor, v.Patch)
	if v.Pre != "" {
		s += "-" + v.Pre
	}
	return s
}

// ParseVersion reads v1.2.3, 1.2.3 or v1.2.3-rc.1.
func ParseVersion(s string) (Version, error) {
	t := strings.TrimPrefix(strings.TrimSpace(s), "v")
	if i := strings.IndexByte(t, '+'); i >= 0 {
		t = t[:i]
	}
	var v Version
	if i := strings.IndexByte(t, '-'); i >= 0 {
		v.Pre, t = t[i+1:], t[:i]
		if v.Pre == "" {
			return v, fmt.Errorf("%q: empty pre-release", s)
		}
	}
	p := strings.Split(t, ".")
	if len(p) != 3 {
		return v, fmt.Errorf("%q is not vMAJOR.MINOR.PATCH", s)
	}
	n := [3]int{}
	for i, x := range p {
		k, err := strconv.Atoi(x)
		if err != nil || k < 0 || (len(x) > 1 && x[0] == '0') {
			return v, fmt.Errorf("%q is not vMAJOR.MINOR.PATCH", s)
		}
		n[i] = k
	}
	v.Major, v.Minor, v.Patch = n[0], n[1], n[2]
	return v, nil
}

// Compare returns -1, 0 or 1. A pre-release sorts before its release;
// pre-releases compare by semver identifier rules.
func (v Version) Compare(o Version) int {
	for _, d := range [][2]int{{v.Major, o.Major}, {v.Minor, o.Minor}, {v.Patch, o.Patch}} {
		if d[0] != d[1] {
			if d[0] < d[1] {
				return -1
			}
			return 1
		}
	}
	switch {
	case v.Pre == o.Pre:
		return 0
	case v.Pre == "":
		return 1
	case o.Pre == "":
		return -1
	}
	a, b := strings.Split(v.Pre, "."), strings.Split(o.Pre, ".")
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] == b[i] {
			continue
		}
		x, xe := strconv.Atoi(a[i])
		y, ye := strconv.Atoi(b[i])
		switch {
		case xe == nil && ye == nil:
			if x < y {
				return -1
			}
			return 1
		case xe == nil:
			return -1
		case ye == nil:
			return 1
		case a[i] < b[i]:
			return -1
		default:
			return 1
		}
	}
	switch {
	case len(a) < len(b):
		return -1
	case len(a) > len(b):
		return 1
	}
	return 0
}

// PathError says why installed -> rel is not allowed.
type PathError struct{ Msg string }

func (e *PathError) Error() string { return e.Msg }

// CheckPath decides whether the installed version may go to rel. Any newer
// version at or above rel.MinUpgradeFrom is allowed, so versions can be
// skipped. The same version is a re-apply (allowed, to repair). Older is a
// downgrade: refused unless allowDowngrade (rollback is the usual way back).
// An installed version that is not semver (a dev build) needs force.
func CheckPath(installed string, rel *Release, allowDowngrade, force bool) error {
	to, err := ParseVersion(rel.Version)
	if err != nil {
		return &PathError{"release version: " + err.Error()}
	}
	if installed == "" {
		return nil // first registration
	}
	from, err := ParseVersion(installed)
	if err != nil {
		if force {
			return nil
		}
		return &PathError{fmt.Sprintf("installed version %q is not a release version; use force to replace it", installed)}
	}
	switch c := from.Compare(to); {
	case c > 0 && !allowDowngrade:
		return &PathError{fmt.Sprintf("%s is older than the installed %s; use rollback, or allow downgrade", to, from)}
	case c < 0 && rel.MinUpgradeFrom != "":
		min, err := ParseVersion(rel.MinUpgradeFrom)
		if err != nil {
			return &PathError{"min_upgrade_from: " + err.Error()}
		}
		if from.Compare(min) < 0 && !force {
			return &PathError{fmt.Sprintf("%s can only be reached from %s or newer; install %s first", to, min, min)}
		}
	}
	return nil
}
