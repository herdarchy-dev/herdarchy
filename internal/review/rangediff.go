package review

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/command"
)

var reRangeDiffEqual = regexp.MustCompile(`^\s*\d+:\s+[0-9a-f]+\s+=\s+\d+:\s+[0-9a-f]+\s+`)

// VerifyRangeDiffUnchanged checks whether rebasing oldBase..oldHead onto
// newBase..newHead produced a strictly linear series with zero patch changes
// (including whitespace) according to `git range-diff`.
// Any comparison failure, merge commit, or non-`=` output returns false (fail-closed).
func VerifyRangeDiffUnchanged(ctx context.Context, runner command.Runner, repoDir, oldBase, oldHead, newBase, newHead string) (bool, error) {
	if runner == nil {
		return false, nil
	}
	oldBase = strings.TrimSpace(oldBase)
	oldHead = strings.TrimSpace(oldHead)
	newBase = strings.TrimSpace(newBase)
	newHead = strings.TrimSpace(newHead)
	if oldBase == "" || oldHead == "" || newBase == "" || newHead == "" {
		return false, nil
	}
	gitArgs := func(rest ...string) []string {
		if strings.TrimSpace(repoDir) != "" {
			return append([]string{"-C", repoDir}, rest...)
		}
		return rest
	}

	// 1. Refuse merge commits in the new range.
	mergesOut, err := runner.Run(ctx, "git", gitArgs("rev-list", "--merges", "--count", newBase+".."+newHead)...)
	if err != nil {
		return false, nil
	}
	merges, err := strconv.Atoi(strings.TrimSpace(string(mergesOut)))
	if err != nil || merges != 0 {
		return false, nil
	}

	// 2. Require identical non-zero commit counts.
	oldCountOut, err := runner.Run(ctx, "git", gitArgs("rev-list", "--count", oldBase+".."+oldHead)...)
	if err != nil {
		return false, nil
	}
	newCountOut, err := runner.Run(ctx, "git", gitArgs("rev-list", "--count", newBase+".."+newHead)...)
	if err != nil {
		return false, nil
	}
	oldCount, err1 := strconv.Atoi(strings.TrimSpace(string(oldCountOut)))
	newCount, err2 := strconv.Atoi(strings.TrimSpace(string(newCountOut)))
	if err1 != nil || err2 != nil || oldCount <= 0 || oldCount != newCount {
		return false, nil
	}

	// 3. Run git range-diff and verify every line is an exact `=` mapping with zero diff hunks.
	rdOut, err := runner.Run(ctx, "git", gitArgs(
		"range-diff", "--no-color", "--no-dual-color",
		fmt.Sprintf("%s..%s", oldBase, oldHead),
		fmt.Sprintf("%s..%s", newBase, newHead),
	)...)
	if err != nil {
		return false, nil
	}
	lines := strings.Split(strings.TrimSpace(string(rdOut)), "\n")
	if len(lines) != oldCount {
		return false, nil
	}
	for _, line := range lines {
		if !reRangeDiffEqual.MatchString(line) {
			return false, nil
		}
	}
	return true, nil
}
