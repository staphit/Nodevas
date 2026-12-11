package html

import (
	"strings"
	"testing"

	"nodevas/internal/document"
)

// The HTML export is a download people open from disk, where a network-path
// reference such as //host/x resolves to file://host/x (a UNC path on Windows,
// fetched with the user's SMB sign-in as the page loads). Neither the Markdown
// nor the HTML page reader may carry one into an <img src> or <a href>.
func TestSecfixDocExportHTMLNetworkPathURLs(t *testing.T) {
	sources := map[string]*document.Doc{
		"markdown": document.Parse(strings.Join([]string{
			"![logo](//attacker.example/s/logo.png)",
			"[doc](//attacker.example/share)",
			// Markdown drops a lone backslash, so each one is written doubled.
			`![unc](\\\\attacker.example\\s\\y.png)`,
			`[mixed](/\\attacker.example/share)`,
			"![three](///attacker.example/s/z.png)",
		}, "\n\n")),
	}
	page, err := ReadHTML(`<p><img src="//attacker.example/s/logo.png" alt="logo">` +
		`<a href="//attacker.example/share">doc</a>` +
		`<img src="\\attacker.example\s\y.png" alt="unc">` +
		`<a href="/\attacker.example/share">mixed</a>` +
		`<img src="///attacker.example/s/z.png" alt="three"></p>`)
	if err != nil {
		t.Fatalf("ReadHTML: %v", err)
	}
	sources["html page"] = page

	for name, doc := range sources {
		t.Run(name, func(t *testing.T) {
			out := RenderHTML(doc, document.Options{})
			secfixDocExportRequireOnlyHTTPS(t, out, `src="`)
			secfixDocExportRequireOnlyHTTPS(t, out, `href="`)
			for _, want := range []string{
				`<img src="https://attacker.example/s/logo.png" alt="logo">`,
				`<a href="https://attacker.example/share"`,
			} {
				if !strings.Contains(out, want) {
					t.Errorf("export is missing %q", want)
				}
			}
		})
	}
}

// secfixDocExportRequireOnlyHTTPS fails when an attribute that names the
// attacker host is anything but an explicit https URL.
func secfixDocExportRequireOnlyHTTPS(t *testing.T, out, attribute string) {
	t.Helper()
	rest := out
	for {
		start := strings.Index(rest, attribute)
		if start < 0 {
			return
		}
		rest = rest[start+len(attribute):]
		end := strings.IndexByte(rest, '"')
		if end < 0 {
			t.Fatalf("unterminated %s in:\n%s", attribute, out)
		}
		value := rest[:end]
		if strings.Contains(value, "attacker.example") && !strings.HasPrefix(value, "https://") {
			t.Errorf("%s%s\" reaches the attacker host without https", attribute, value)
		}
		rest = rest[end:]
	}
}
