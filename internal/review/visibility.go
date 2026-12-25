package review

import (
	"path"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/vcs"
)

// NormalizeRepoRef converts common Git remote URLs into canonical lowercase
// host/owner/repo and owner/repo identifiers for rule matching.
func NormalizeRepoRef(remoteURL string) (hostPath, ownerRepo string) {
	return vcs.NormalizeRepoRef(remoteURL)
}

// IsPublicRepo determines whether a repository should be treated as public
// (requiring pre-push review) based on configured private/public rules.
//
// Precedence:
//  1. Most specific matching rule wins (exact match > glob/prefix match, longer pattern wins).
//  2. On an exact tie between public and private rules, public wins (fail-safe).
//  3. Unknown or unmatched remote URLs default to true (public / fail-safe).
func IsPublicRepo(remoteURL string, publicRules, privateRules []string) bool {
	hostPath, ownerRepo := NormalizeRepoRef(remoteURL)
	if hostPath == "" && ownerRepo == "" {
		return true
	}
	bestPub := bestMatchScore(publicRules, hostPath, ownerRepo)
	bestPriv := bestMatchScore(privateRules, hostPath, ownerRepo)
	if bestPub == 0 && bestPriv == 0 {
		return true
	}
	return bestPub >= bestPriv
}

func bestMatchScore(rules []string, hostPath, ownerRepo string) int {
	best := 0
	for _, rule := range rules {
		if sc := matchRuleScore(rule, hostPath, ownerRepo); sc > best {
			best = sc
		}
	}
	return best
}

func matchRuleScore(rule, hostPath, ownerRepo string) int {
	r := strings.ToLower(strings.TrimSpace(rule))
	if r == "" {
		return 0
	}
	if r == hostPath {
		return 10000 + len(r)
	}
	if r == ownerRepo {
		return 9000 + len(r)
	}
	if strings.HasSuffix(r, "/*") {
		prefix := strings.TrimSuffix(r, "*")
		if strings.HasPrefix(hostPath, prefix) {
			return 5000 + len(prefix)
		}
		if strings.HasPrefix(ownerRepo, prefix) {
			return 4000 + len(prefix)
		}
	}
	if ok, _ := path.Match(r, hostPath); ok {
		return 3000 + len(r)
	}
	if ok, _ := path.Match(r, ownerRepo); ok {
		return 2000 + len(r)
	}
	return 0
}
