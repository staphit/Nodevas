package document

import "testing"

// An exported HTML file is opened from disk, so its base URL is file:///….
// A network-path reference (`//host/x`, or any slash/backslash mix a browser
// reads the same way) then resolves to file://host/x, which Windows opens as
// the UNC path \\host\x: an image there makes Windows try SMB sign-in to that
// host as soon as the page loads, with no click. Word treats a `\\host` link
// target the same way. SafeURL must never hand such a reference through as a
// harmless "relative" one.
func TestSecfixDocExportNetworkPathURL(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		// The plain protocol-relative form is pinned to https, so the export
		// shows the same web image the app does instead of inheriting file:.
		{"protocol relative image", "//attacker.example/s/logo.png", "https://attacker.example/s/logo.png"},
		{"protocol relative link", "//attacker.example/share", "https://attacker.example/share"},
		{"protocol relative with query", "//example.com/a.png?x=1#y", "https://example.com/a.png?x=1#y"},
		{"protocol relative after trim", "  //example.com/a.png ", "https://example.com/a.png"},
		{"protocol relative rebuilt from controls", "/\t/attacker.example/a.png", "https://attacker.example/a.png"},

		// Backslash and mixed forms: a browser reads `\` as `/` here, and
		// Windows reads a leading `\\` as a UNC path, so none is a real
		// relative reference.
		{"unc backslashes", `\\attacker.example\share\a.png`, ""},
		{"slash then backslash", `/\attacker.example/a.png`, ""},
		{"backslash then slash", `\/attacker.example/a.png`, ""},
		{"unc with forward path", `\\attacker.example/share/a.png`, ""},
		{"backslash rebuilt from controls", "\\\t\\attacker.example\\a.png", ""},
		{"backslash in relative path", `images\a.png`, ""},
		{"backslash in absolute path", `/files\a.png`, ""},

		// More than two leading slashes is not a plain host reference either.
		{"three slashes", "///attacker.example/a.png", ""},
		{"four slashes", "////attacker.example/share/a.png", ""},
		{"bare double slash", "//", ""},

		// Ordinary relative references keep working, and a backslash after the
		// path (in the query or fragment) cannot reach a host.
		{"absolute path stays", "/api/nodes/n1/files/a.png", "/api/nodes/n1/files/a.png"},
		{"relative path stays", "attachments/a.png", "attachments/a.png"},
		{"single slash then path stays", "/a//b.png", "/a//b.png"},
		{"backslash in query stays", `/search?q=a\b`, `/search?q=a\b`},
		{"backslash in fragment stays", `#a\b`, `#a\b`},

		// Explicit schemes are judged by the allowlist as before.
		{"https with backslashes stays https", `https:\\example.com\a.png`, `https:\\example.com\a.png`},
		{"file unc", "file://attacker.example/share/a.png", ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := SafeURL(test.raw); got != test.want {
				t.Fatalf("SafeURL(%q) = %q, want %q", test.raw, got, test.want)
			}
		})
	}
}
