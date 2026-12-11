package runnerwire

import "testing"

// S4: an origin URL reaches the hub without the credentials a clone URL can
// carry, whatever its form; a path or scp-like remote goes as it is.
func TestSecfixRunnerMiscPublicRemote(t *testing.T) {
	const tok = "ghp_SECFIXRUNNERMISC0123456789abcdefAB"
	for in, want := range map[string]string{
		"https://x-access-token:" + tok + "@github.com/org/repo.git": "https://github.com/org/repo.git",
		"https://oauth2:" + tok + "@gitlab.example/o/r.git":          "https://gitlab.example/o/r.git",
		"https://" + tok + "@github.com/o/r.git":                     "https://github.com/o/r.git",
		"http://user:p%40ss@host.example:8080/o/r":                   "http://host.example:8080/o/r",
		"https://user:" + tok + "@host.example":                      "https://host.example",
		"ssh://git@github.com/o/r.git":                               "ssh://github.com/o/r.git",
		"ssh://git:" + tok + "@host.example:2222/o/r.git":            "ssh://host.example:2222/o/r.git",
		"git+ssh://me:" + tok + "@host.example/o/r.git":              "git+ssh://host.example/o/r.git",
		"ftps://me:" + tok + "@host.example/o/r.git":                 "ftps://host.example/o/r.git",
		"persistent-https::https://me:" + tok + "@host.example/o/r":  "persistent-https::https://host.example/o/r",
		// A password git cannot read (unencoded '/', '#', '?', '@', '%').
		"https://me:" + tok + "/x@host.example/o/r.git": "https://host.example/o/r.git",
		"https://me:a#" + tok + "@host.example/o/r.git": "https://host.example/o/r.git",
		"https://me:a?" + tok + "@host.example/o/r.git": "https://host.example/o/r.git",
		"https://me:a@" + tok + "@host.example/o/r.git": "https://host.example/o/r.git",
		"https://me:%zz" + tok + "@host.example/o/r":    "https://host.example/o/r",
		// Extra slashes after "://": git hands the URL to curl, which still
		// logs in with the user and password.
		"https:///x-access-token:" + tok + "@github.com/org/repo.git": "https://github.com/org/repo.git",
		"http:///me:" + tok + "@127.0.0.1:18769/o/r.git":              "http://127.0.0.1:18769/o/r.git",
		"https:////me:" + tok + "@host.example/o/r.git":               "https://host.example/o/r.git",
		// A file URL's own authority has no use for a user either; its path
		// may hold an '@'.
		"file://me:" + tok + "@host.example/srv/r.git": "file://host.example/srv/r.git",
		// A token in the query or fragment.
		"https://host.example/o/r.git?private_token=" + tok: "https://host.example/o/r.git",
		"https://host.example/o/r.git#" + tok:               "https://host.example/o/r.git",
		// Nothing to hide.
		"https://github.com/o/r.git":      "https://github.com/o/r.git",
		"https://[::1]:8080/o/r.git":      "https://[::1]:8080/o/r.git",
		"git://host.example/o/r.git":      "git://host.example/o/r.git",
		"file:///home/me/repos@2/app.git": "file:///home/me/repos@2/app.git",
		"FILE:///home/me/repos@2/app.git": "FILE:///home/me/repos@2/app.git",
		"file://localhost/srv/r@2/app":    "file://localhost/srv/r@2/app",
		"git@github.com:o/r.git":          "git@github.com:o/r.git",
		"/home/me/upstream":               "/home/me/upstream",
		`C:\code\upstream`:                `C:\code\upstream`,
		"../upstream":                     "../upstream",
		"":                                "",
	} {
		if got := PublicRemote(in); got != want {
			t.Errorf("PublicRemote(%q) = %q, want %q", in, got, want)
		}
	}
}
