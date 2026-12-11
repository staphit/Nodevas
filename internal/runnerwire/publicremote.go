package runnerwire

import "strings"

// PublicRemote is Repo.Remote as it may leave the runner: the origin URL
// without the user name and password a clone URL can carry
// (https://user:token@host/…, a bare token as the user), or a query or
// fragment (?private_token=…). The hub only shows it, to the owner and to
// administrators, and a token in it must stay on the runner. Both ends apply
// it: the runner before a hello, the hub for an older runner's.
//
// It is plain text work, not a URL parser, so a password git itself could
// not read (an unencoded '/', '#' or '@') goes too: everything after "://"
// up to the last '@' is dropped, however many slashes follow "://" (git
// hands https:///me:token@host/… to curl, which logs in with it). A path,
// scp-like user@host:path (whose user is no secret) and the path of a
// file:// URL, where an '@' is part of a folder name, are kept as they are.
func PublicRemote(remote string) string {
	i := strings.Index(remote, "://")
	if i < 0 {
		return remote
	}
	head, rest := remote[:i+3], remote[i+3:]
	scheme := remote[:i]
	if j := strings.LastIndex(scheme, "::"); j >= 0 {
		scheme = scheme[j+2:] // transport::scheme://…
	}
	if strings.EqualFold(scheme, "file") {
		// Only a user before the path goes (file://me@host/path).
		authority := rest
		if slash := strings.IndexByte(rest, '/'); slash >= 0 {
			authority = rest[:slash]
		}
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			return head + rest[at+1:]
		}
		return remote
	}
	if at := strings.LastIndexByte(rest, '@'); at >= 0 {
		rest = rest[at+1:]
	}
	if end := strings.IndexAny(rest, "?#"); end >= 0 {
		rest = rest[:end]
	}
	return head + rest
}
