package docx

import (
	"strings"
	"testing"

	"nodevas/internal/document"
)

// Word follows a `\\host\share` or `//host/share` hyperlink target as a UNC
// path, which sends the reader's Windows sign-in to that host on click. The
// export may only keep a protocol-relative link as an explicit https one.
func TestSecfixDocExportDOCXNetworkPathLinks(t *testing.T) {
	data, err := RenderDOCX(document.Parse(strings.Join([]string{
		"[doc](//attacker.example/share)",
		// Markdown drops a lone backslash, so each one is written doubled.
		`[unc](\\\\attacker.example\\share\\a.docx)`,
		`[mixed](/\\attacker.example/share)`,
		"![img](//attacker.example/s/logo.png)",
	}, "\n\n")), document.Options{})
	if err != nil {
		t.Fatalf("RenderDOCX: %v", err)
	}
	targets := attributeValues(t, readPart(t, data, "word/_rels/document.xml.rels"), "Relationship", "Target")
	for target := range targets {
		if strings.Contains(target, "attacker.example") && !strings.HasPrefix(target, "https://") {
			t.Errorf("hyperlink target %q reaches the attacker host without https", target)
		}
	}
	for _, want := range []string{"https://attacker.example/share", "https://attacker.example/s/logo.png"} {
		if !targets[want] {
			t.Errorf("hyperlink target %q missing; got %v", want, targets)
		}
	}
}
