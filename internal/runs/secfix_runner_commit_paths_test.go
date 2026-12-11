package runs

import "testing"

// A path a case-insensitive file system takes for a sensitive one is
// sensitive too: a macOS checkout opens package.jſon (a long s) as
// package.json, and a Windows one takes ı (a dotless i) for I.
func TestSecfixCommitPathsSensitiveFoldedNames(t *testing.T) {
	for _, p := range []string{"opencode.jſon", ".agentſ/hooks.json", "_agentſ/mcp_config.json", ".claude/ſettingſ.json",
		"package.jſon", "ſcriptſ/build.sh", "Makefıle", ".gıthub/workflows/ci.yml", "requirementſ.txt", ".ENV",
		"opencode‌.json"} {
		if !SensitivePath(p) {
			t.Errorf("%s is not sensitive", p)
		}
	}
}
