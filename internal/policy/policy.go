// Package policy reads the per-workload settings that users put on their own
// Deployments, StatefulSets and DaemonSets, so that Deities can discover what
// to watch from the cluster instead of from config.toml.
//
// A workload opts in with the label
//
//	deities.io/watch: "true"
//
// and may refine the behaviour with these annotations:
//
//	deities.io/containers:   comma-separated container names (default: all)
//	deities.io/semver:       constraint such as "^1.2"; moves the image to the newest matching tag
//	deities.io/tag-pattern:  regular expression the tags considered must match
//	deities.io/dry-run:      "true" to only report what would happen
//	deities.io/rollback:     "true"/"false" to override the global rollback setting
package policy

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/1995parham/deities/internal/semver"
)

const (
	// LabelWatch is the label that opts a workload in. It is a label rather
	// than an annotation so that the API server can filter on it.
	LabelWatch = "deities.io/watch"

	AnnotationContainers = "deities.io/containers"
	AnnotationSemver     = "deities.io/semver"
	AnnotationTagPattern = "deities.io/tag-pattern"
	AnnotationDryRun     = "deities.io/dry-run"
	AnnotationRollback   = "deities.io/rollback"
)

// ErrInvalidAnnotation is returned when an annotation cannot be understood.
var ErrInvalidAnnotation = errors.New("invalid annotation")

// Options are the per-workload settings. The zero value watches every
// container, tracks its tag as written, and defers to the global settings.
type Options struct {
	// Containers restricts the watch; empty means every container.
	Containers []string
	// Semver, when set, makes Deities move the image to the newest tag that
	// satisfies it.
	Semver *semver.Constraints
	// TagPattern, when set, restricts the tags considered when resolving a
	// newer one.
	TagPattern *regexp.Regexp
	// DryRun and Rollback override the global settings when non-nil.
	DryRun   *bool
	Rollback *bool
}

// Parse reads Options from a workload's annotations.
func Parse(annotations map[string]string) (Options, error) {
	var (
		opts Options
		err  error
	)

	if raw := strings.TrimSpace(annotations[AnnotationContainers]); raw != "" {
		for name := range strings.SplitSeq(raw, ",") {
			if name = strings.TrimSpace(name); name != "" {
				opts.Containers = append(opts.Containers, name)
			}
		}
	}

	if raw := strings.TrimSpace(annotations[AnnotationSemver]); raw != "" {
		opts.Semver, err = semver.ParseConstraints(raw)
		if err != nil {
			return Options{}, fmt.Errorf("%w: %s: %w", ErrInvalidAnnotation, AnnotationSemver, err)
		}
	}

	if raw := strings.TrimSpace(annotations[AnnotationTagPattern]); raw != "" {
		opts.TagPattern, err = regexp.Compile(raw)
		if err != nil {
			return Options{}, fmt.Errorf("%w: %s: %w", ErrInvalidAnnotation, AnnotationTagPattern, err)
		}
	}

	if opts.DryRun, err = parseBool(annotations, AnnotationDryRun); err != nil {
		return Options{}, err
	}

	if opts.Rollback, err = parseBool(annotations, AnnotationRollback); err != nil {
		return Options{}, err
	}

	return opts, nil
}

func parseBool(annotations map[string]string, key string) (*bool, error) {
	raw, present := annotations[key]
	if !present || strings.TrimSpace(raw) == "" {
		return nil, nil //nolint:nilnil // nil means "not set".
	}

	value, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %q is not a boolean", ErrInvalidAnnotation, key, raw)
	}

	return &value, nil
}

// Watches reports whether the named container is covered.
func (o Options) Watches(container string) bool {
	return len(o.Containers) == 0 || slices.Contains(o.Containers, container)
}

// TracksTags reports whether the image tag is chosen by Deities rather than
// written by the user.
func (o Options) TracksTags() bool {
	return o.Semver != nil || o.TagPattern != nil
}

// IsWatched reports whether labels opt the workload in.
func IsWatched(labels map[string]string) bool {
	value, present := labels[LabelWatch]
	if !present {
		return false
	}

	enabled, err := strconv.ParseBool(value)

	return err == nil && enabled
}

// Resolve returns override when it is set and fallback otherwise.
func Resolve(override *bool, fallback bool) bool {
	if override != nil {
		return *override
	}

	return fallback
}
