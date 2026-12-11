package pathfold

import "testing"

func TestSecfixCommitPathsFold(t *testing.T) {
	same := map[string]string{
		"settings.json": "ſettingſ.json", // a long s (macOS folds it to s)
		".ssh":          ".ßh",           // full folding: ß is ss
		"x.keystore":    "x.keyﬆore",     // the st ligature
		"id_rsa":        "ıd_rsa",        // a dotless i (Windows takes it for I)
		"kelvin":        "Kelvin",        // the Kelvin sign
		".git":          ".GIT",
		"opencode.json": "opencode‌.json", // a format character, which HFS+ ignores
		"café":          "café",          // decomposed or not
		"Straße":        "STRASSE",
	}
	for a, b := range same {
		if Fold(a) != Fold(b) || !Equal(a, b) {
			t.Errorf("Fold(%q) = %q, Fold(%q) = %q: want the same", a, Fold(a), b, Fold(b))
		}
	}
	for a, b := range map[string]string{"settings.json": "setting.json", ".env": "．env", "id_rsa": "id_rsa.pub"} {
		if Equal(a, b) {
			t.Errorf("%q and %q fold the same", a, b)
		}
	}
	if got := Fold("Docs/README.md"); got != "docs/readme.md" {
		t.Errorf("Fold of ASCII = %q", got)
	}
}
