// Package semver is a small, dependency-free implementation of the subset of
// semantic versioning that Deities needs to pick the newest image tag: parsing
// tags such as "v1.2.3", "1.2" or "2.0.0-rc.1", and checking them against
// constraints such as "^1.2", "~1.2.3", ">=1.0, <2" or "1.x || >=3".
package semver

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	// ErrInvalidVersion is returned for strings that are not versions.
	ErrInvalidVersion = errors.New("invalid version")
	// ErrInvalidConstraint is returned for malformed constraint expressions.
	ErrInvalidConstraint = errors.New("invalid constraint")
)

// The parts of a version, numbered as partial.parts counts them and as
// rangeOf bumps them.
const (
	majorPart = 1
	minorPart = 2
	patchPart = 3
)

// Version is a parsed semantic version. Missing minor and patch parts of a
// tag such as "1.2" are zero.
type Version struct {
	Major, Minor, Patch uint64
	Pre                 []string
	Original            string
}

// Parse parses a version. A leading "v" is accepted, the minor and patch
// parts may be omitted, and build metadata ("+...") is ignored.
func Parse(text string) (Version, error) {
	partial, err := parsePartial(text)
	if err != nil {
		return Version{}, err
	}

	if partial.wildcard {
		return Version{}, fmt.Errorf("%w: %q contains a wildcard", ErrInvalidVersion, text)
	}

	return partial.version(text), nil
}

// Compare returns -1, 0 or 1 when v is lower than, equal to or greater than
// other. Pre-release versions sort below their release, as in the spec.
func (v Version) Compare(other Version) int {
	for _, pair := range [][2]uint64{{v.Major, other.Major}, {v.Minor, other.Minor}, {v.Patch, other.Patch}} {
		if pair[0] != pair[1] {
			if pair[0] < pair[1] {
				return -1
			}

			return 1
		}
	}

	return comparePre(v.Pre, other.Pre)
}

func (v Version) String() string {
	out := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if len(v.Pre) > 0 {
		out += "-" + strings.Join(v.Pre, ".")
	}

	return out
}

func comparePre(left, right []string) int {
	switch {
	case len(left) == 0 && len(right) == 0:
		return 0
	case len(left) == 0:
		return 1
	case len(right) == 0:
		return -1
	}

	for i := 0; i < len(left) && i < len(right); i++ {
		if result := compareIdentifier(left[i], right[i]); result != 0 {
			return result
		}
	}

	return cmp.Compare(len(left), len(right))
}

func compareIdentifier(left, right string) int {
	leftNum, leftErr := strconv.ParseUint(left, 10, 64)
	rightNum, rightErr := strconv.ParseUint(right, 10, 64)

	switch {
	case leftErr == nil && rightErr == nil:
		switch {
		case leftNum < rightNum:
			return -1
		case leftNum > rightNum:
			return 1
		default:
			return 0
		}
	case leftErr == nil:
		return -1 // numeric identifiers sort below alphanumeric ones
	case rightErr == nil:
		return 1
	default:
		return strings.Compare(left, right)
	}
}

// partial is a version whose minor and patch parts may be missing or wildcards.
type partial struct {
	major, minor, patch uint64
	// parts says how many of major/minor/patch were given explicitly (1..3).
	parts    int
	wildcard bool
	pre      []string
}

func (p partial) version(original string) Version {
	return Version{Major: p.major, Minor: p.minor, Patch: p.patch, Pre: p.pre, Original: original}
}

func isWildcard(s string) bool {
	return s == "x" || s == "X" || s == "*"
}

func parsePartial(text string) (partial, error) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(text), "v")
	trimmed, _, _ = strings.Cut(trimmed, "+")

	core, pre, hasPre := strings.Cut(trimmed, "-")

	out, err := parseCore(core, text)
	if err != nil {
		return partial{}, err
	}

	if hasPre {
		if out.wildcard || pre == "" {
			return partial{}, fmt.Errorf("%w: %q", ErrInvalidVersion, text)
		}

		out.pre = strings.Split(pre, ".")
	}

	return out, nil
}

// parseCore parses the major, minor and patch parts of core, the version
// text without its pre-release. text is the full version, for the error.
func parseCore(core, text string) (partial, error) {
	parts := strings.Split(core, ".")
	if core == "" || len(parts) > patchPart {
		return partial{}, fmt.Errorf("%w: %q", ErrInvalidVersion, text)
	}

	var (
		out    partial
		fields = [3]*uint64{&out.major, &out.minor, &out.patch}
	)

	for i, part := range parts {
		if isWildcard(part) {
			out.wildcard = true

			break
		}

		number, err := strconv.ParseUint(part, 10, 64)
		if err != nil || (len(part) > 1 && part[0] == '0') {
			return partial{}, fmt.Errorf("%w: %q", ErrInvalidVersion, text)
		}

		*fields[i] = number
		out.parts = i + 1
	}

	return out, nil
}

// comparator is a single "operator version" test, e.g. ">=1.2.0".
type comparator struct {
	op      string
	version Version
}

func (c comparator) check(v Version) bool {
	cmp := v.Compare(c.version)

	switch c.op {
	case "=":
		return cmp == 0
	case "!=":
		return cmp != 0
	case ">":
		return cmp > 0
	case ">=":
		return cmp >= 0
	case "<":
		return cmp < 0
	case "<=":
		return cmp <= 0
	default:
		return false
	}
}

// group is a set of comparators that must all hold.
type group struct {
	comparators []comparator
	// allowPre is set when the group itself mentions a pre-release, which is
	// what opts that group in to matching pre-release versions.
	allowPre bool
}

func (g group) check(v Version) bool {
	if len(v.Pre) > 0 && !g.allowPre {
		return false
	}

	for _, c := range g.comparators {
		if !c.check(v) {
			return false
		}
	}

	return true
}

// Constraints is a parsed constraint expression: groups joined by "||", each
// made of comparators joined by "," or spaces.
type Constraints struct {
	groups []group
	source string
}

func (c *Constraints) String() string {
	if c == nil {
		return ""
	}

	return c.source
}

// Check reports whether v satisfies the constraints. Pre-release versions only
// satisfy a group that itself names a pre-release.
func (c *Constraints) Check(v Version) bool {
	if c == nil {
		return len(v.Pre) == 0
	}

	for _, g := range c.groups {
		if g.check(v) {
			return true
		}
	}

	return false
}

var comparatorPattern = regexp.MustCompile(`^(>=|<=|!=|==|=|>|<|\^|~>|~)?\s*(\S+)$`)

// ParseConstraints parses an expression such as "^1.2", "~1.2.3",
// ">=1.0, <2.0", "1.x" or "1.x || >=3". Partial versions are completed with
// zeros for the ordering operators, and expand to a range for "=", "^" and
// "~" (so "1.2" means ">=1.2.0, <1.3.0").
func ParseConstraints(expression string) (*Constraints, error) {
	if strings.TrimSpace(expression) == "" {
		return nil, fmt.Errorf("%w: empty expression", ErrInvalidConstraint)
	}

	out := &Constraints{groups: nil, source: expression}

	for alternative := range strings.SplitSeq(expression, "||") {
		parsed, err := parseGroup(alternative)
		if err != nil {
			return nil, err
		}

		out.groups = append(out.groups, parsed)
	}

	return out, nil
}

func parseGroup(text string) (group, error) {
	// Normalize "a, b" and ">= 1.0" so that every comparator is one token.
	text = strings.ReplaceAll(text, ",", " ")
	text = regexp.MustCompile(`(>=|<=|!=|==|=|>|<|\^|~>|~)\s+`).ReplaceAllString(text, "$1")

	fields := strings.Fields(text)
	if len(fields) == 0 {
		return group{}, fmt.Errorf("%w: empty alternative", ErrInvalidConstraint)
	}

	out := group{comparators: nil, allowPre: false}

	for _, field := range fields {
		match := comparatorPattern.FindStringSubmatch(field)
		if match == nil {
			return group{}, fmt.Errorf("%w: %q", ErrInvalidConstraint, field)
		}

		parsed, err := parsePartial(match[2])
		if err != nil {
			return group{}, fmt.Errorf("%w: %q: %w", ErrInvalidConstraint, field, err)
		}

		if len(parsed.pre) > 0 {
			out.allowPre = true
		}

		out.comparators = append(out.comparators, expand(match[1], parsed, match[2])...)
	}

	return out, nil
}

// expand turns one operator and partial version into plain comparators.
func expand(op string, p partial, original string) []comparator {
	low := p.version(original)

	switch op {
	case "", "=", "==":
		return exactRange(p, low)
	case "^":
		return caretRange(p, low)
	case "~", "~>":
		return tildeRange(p, low)
	default:
		return []comparator{{op: op, version: low}}
	}
}

// exactRange expands "=": a full version matches itself only, and a partial
// one matches every version that starts with it.
func exactRange(p partial, low Version) []comparator {
	if p.parts == patchPart && !p.wildcard {
		return []comparator{{op: "=", version: low}}
	}

	return rangeOf(p, low, p.parts) // "1.2", "1.x", "*"
}

// caretRange expands "^": everything up to the next change of the left-most
// non-zero part.
func caretRange(p partial, low Version) []comparator {
	switch {
	case p.parts <= majorPart || p.major > 0:
		return rangeOf(p, low, majorPart)
	case p.parts == minorPart || p.minor > 0:
		return rangeOf(p, low, minorPart)
	default:
		return rangeOf(p, low, patchPart)
	}
}

// tildeRange expands "~": patch changes when the minor part is given, minor
// changes otherwise.
func tildeRange(p partial, low Version) []comparator {
	if p.parts <= majorPart {
		return rangeOf(p, low, majorPart)
	}

	return rangeOf(p, low, minorPart)
}

// rangeOf returns ">=low" plus an upper bound that bumps the given part
// (1=major, 2=minor, 3=patch). A bare wildcard has no upper bound.
func rangeOf(p partial, low Version, bump int) []comparator {
	if p.parts == 0 {
		return []comparator{{op: ">=", version: Version{Major: 0, Minor: 0, Patch: 0, Pre: nil, Original: ""}}}
	}

	upper := Version{Major: low.Major, Minor: low.Minor, Patch: low.Patch, Pre: nil, Original: ""}

	switch bump {
	case majorPart:
		upper.Major++
		upper.Minor, upper.Patch = 0, 0
	case minorPart:
		upper.Minor++
		upper.Patch = 0
	default:
		upper.Patch++
	}

	return []comparator{{op: ">=", version: low}, {op: "<", version: upper}}
}

// Latest returns the highest tag that satisfies constraints and matches
// pattern. Either may be nil: a nil constraint accepts every release version,
// and a nil pattern accepts every tag. Tags that are not versions are ignored,
// unless constraints is nil and pattern is set, in which case the
// lexicographically greatest matching tag wins (which suits date-like tags such
// as "20260131"). skip lists tags that must not be returned.
func Latest(tags []string, constraints *Constraints, pattern *regexp.Regexp, skip map[string]struct{}) (string, bool) {
	best, found := latestVersion(tags, constraints, pattern, skip)
	if found || constraints != nil || pattern == nil {
		return best, found
	}

	// Pattern only, and nothing parsed as a version: fall back to ordering
	// the matching tags as plain strings.
	return latestString(tags, pattern, skip)
}

// latestVersion returns the highest tag that parses as a version and passes
// candidate.
func latestVersion(
	tags []string, constraints *Constraints, pattern *regexp.Regexp, skip map[string]struct{},
) (string, bool) {
	var (
		best    string
		bestVer Version
		found   bool
	)

	for _, tag := range tags {
		version, ok := candidate(tag, constraints, pattern, skip)
		if !ok {
			continue
		}

		if !found || version.Compare(bestVer) > 0 || (version.Compare(bestVer) == 0 && tag > best) {
			best, bestVer, found = tag, version, true
		}
	}

	return best, found
}

// candidate parses tag and reports whether Latest may return it: it is not
// skipped, it matches pattern, and it satisfies constraints (or, with no
// constraints, it is not a pre-release).
func candidate(
	tag string, constraints *Constraints, pattern *regexp.Regexp, skip map[string]struct{},
) (Version, bool) {
	var version Version

	if _, skipped := skip[tag]; skipped {
		return version, false
	}

	if pattern != nil && !pattern.MatchString(tag) {
		return version, false
	}

	version, err := Parse(tag)
	if err != nil {
		return version, false
	}

	if constraints != nil && !constraints.Check(version) {
		return version, false
	}

	if constraints == nil && len(version.Pre) > 0 {
		return version, false
	}

	return version, true
}

// latestString returns the greatest tag, as a plain string, that is not
// skipped and matches pattern.
func latestString(tags []string, pattern *regexp.Regexp, skip map[string]struct{}) (string, bool) {
	var (
		best  string
		found bool
	)

	for _, tag := range tags {
		if _, skipped := skip[tag]; skipped || !pattern.MatchString(tag) {
			continue
		}

		if !found || tag > best {
			best, found = tag, true
		}
	}

	return best, found
}

// Newer reports whether moving from the tag current to the tag candidate is an
// upgrade. It exists so that a constraint can never downgrade a workload: when
// both tags are versions they are compared as versions, a current tag that is
// not a version ("latest", "stable") is always replaced, and anything else is
// compared as plain strings (which orders date-like tags correctly).
func Newer(current, candidate string) bool {
	next, nextErr := Parse(candidate)
	prev, prevErr := Parse(current)

	switch {
	case nextErr == nil && prevErr == nil:
		return next.Compare(prev) > 0
	case nextErr == nil && prevErr != nil:
		return true
	default:
		return candidate > current
	}
}
