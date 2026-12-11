package store

import (
	"errors"
	"testing"
)

// The Explorer's workspace files hide secrets by any name the file system
// takes for theirs: a macOS hub opens ſecrets.yaml, with a long s, as
// secrets.yaml.
func TestSecfixCommitPathsWorkspaceFoldedSecretNames(t *testing.T) {
	root := t.TempDir()
	s := NewStore(root)
	for _, name := range []string{"secrets.yaml", "credentials.json", "runner.json", "x.keystore", "keys/id_rsa",
		".git-credentials"} {
		workspaceFile(t, root, name, []byte("SECRET\n"))
	}
	for _, rel := range []string{"ſecrets.yaml", "credentialſ.json", "runner.jſon", "x.keyſtore", "x.keyﬆore",
		"keys/id_rſa", "keys/ıd_rsa", ".git-credentialſ", "ſecrets‌.yaml"} {
		if f, err := s.ReadWorkspaceFile(rel); !errors.Is(err, ErrHiddenFile) {
			t.Errorf("%q = %q, %v, want ErrHiddenFile", rel, f.Content, err)
		}
	}
}
