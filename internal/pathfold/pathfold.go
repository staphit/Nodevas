// Package pathfold compares file names the way a file system that ignores
// letter case does, for guards that look a name up in a list: the agent
// config a run's commit leaves out, the secrets repo browsing hides, the
// paths an unattended merge must not change.
//
// Folding ASCII only (strings.ToLower, git's icase pathspecs) is not enough.
// macOS (APFS, case-insensitive by default) folds every Unicode letter, so
// an agent's "ſettings.json" (a long s) is what a CLI opening settings.json
// gets there, and "ſecrets.yaml" opens secrets.yaml. Windows (NTFS) compares
// names in upper case, where ı (a dotless i) is I. And macOS's older HFS+
// ignores format characters such as a zero-width non-joiner in a name.
package pathfold

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Fold is name folded so that two names one of those file systems takes for
// the same name fold to the same string: canonically decomposed, with full
// Unicode case folding (ſ is s, ß is ss, the Kelvin sign is k), each rune
// taken through its upper case (ı is i), format characters dropped, and
// composed again. It may fold together names a file system keeps apart,
// which for a deny list only means hiding a little more.
func Fold(name string) string {
	ascii := true
	for i := 0; i < len(name); i++ {
		if name[i] >= utf8.RuneSelf {
			ascii = false
			break
		}
	}
	if ascii {
		return strings.ToLower(name)
	}
	folded := cases.Fold().String(norm.NFD.String(name))
	folded = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return unicode.ToLower(unicode.ToUpper(r))
	}, folded)
	return norm.NFC.String(folded)
}

// Equal reports whether a and b fold to the same name (Fold).
func Equal(a, b string) bool {
	return a == b || Fold(a) == Fold(b)
}
