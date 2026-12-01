package xexec

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Version runs name with args and reads a major.minor from its trimmed output
// through pattern, whose first two groups hold the digits. Unreadable output
// fails as "unexpected <name> <args> output: %q".
func Version(ctx context.Context, r Runner, pattern *regexp.Regexp, name string, args ...string) (major, minor int, err error) {
	out, err := r(ctx, "", name, args...)
	if err != nil {
		return 0, 0, err
	}
	m := pattern.FindStringSubmatch(strings.TrimSpace(string(out)))
	if m == nil {
		return 0, 0, fmt.Errorf("unexpected %s output: %q", strings.Join(append([]string{name}, args...), " "), out)
	}
	major, _ = strconv.Atoi(m[1])
	minor, _ = strconv.Atoi(m[2])
	return major, minor, nil
}
