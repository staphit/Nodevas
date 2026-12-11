package runners

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"nodevas/internal/runnerwire"
)

// secfixRunnerMiscToken is a made-up GitHub token in an origin URL.
const secfixRunnerMiscToken = "ghp_SECFIXRUNNERMISC0123456789abcdefAB"

func secfixRunnerMiscRepos() []runnerwire.Repo {
	return []runnerwire.Repo{
		{ID: "r1", Name: "a", Remote: "https://x-access-token:" + secfixRunnerMiscToken + "@github.com/org/repo.git"},
		{ID: "r2", Name: "b", Remote: "https://" + secfixRunnerMiscToken + "@github.com/o/r.git"},
		{ID: "r3", Name: "c", Remote: "git@github.com:o/r.git"},
	}
}

var secfixRunnerMiscWant = []string{"https://github.com/org/repo.git", "https://github.com/o/r.git", "git@github.com:o/r.git"}

// S4: an older runner's hello with credentials in a repo's origin URL is
// neither stored nor shown with them, to an administrator least of all; a
// row stored before this hub is read without them too.
func TestSecfixRunnerMiscHelloRemotesStoredWithoutCredentials(t *testing.T) {
	reg, _ := newRegistry(t)
	ctx := context.Background()
	runner, _, err := reg.Create(ctx, ann, "ann pc")
	if err != nil {
		t.Fatal(err)
	}
	info := runnerwire.Info{Version: "v", Capabilities: []string{runnerwire.CapHeadless}, Repos: secfixRunnerMiscRepos()}
	if err := reg.SetHello(ctx, runner.ID, info); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(info.Repos[0].Remote, secfixRunnerMiscToken) {
		t.Fatal("SetHello changed the caller's hello")
	}
	var stored string
	if err := reg.db.QueryRowContext(ctx, `SELECT info FROM runners WHERE id = ?`, runner.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, secfixRunnerMiscToken) {
		t.Fatalf("stored hello carries the token: %s", stored)
	}
	check := func(what string, got runnerwire.Runner) {
		t.Helper()
		if got.Info == nil || len(got.Info.Repos) != len(secfixRunnerMiscWant) {
			t.Fatalf("%s: info = %+v", what, got.Info)
		}
		for i, repo := range got.Info.Repos {
			if repo.Remote != secfixRunnerMiscWant[i] {
				t.Errorf("%s: %s remote = %q, want %q", what, repo.ID, repo.Remote, secfixRunnerMiscWant[i])
			}
		}
	}
	list, err := reg.List(ctx, admin)
	if err != nil || len(list) != 1 {
		t.Fatalf("admin list = %+v, %v", list, err)
	}
	check("admin list", list[0])

	// Stored by a hub before this one.
	raw, _ := json.Marshal(info)
	if _, err := reg.db.ExecContext(ctx, `UPDATE runners SET info = ? WHERE id = ?`, string(raw), runner.ID); err != nil {
		t.Fatal(err)
	}
	got, err := reg.Get(ctx, runner.ID)
	if err != nil {
		t.Fatal(err)
	}
	check("old row", got)
}

// S4: a repo admin answer (the built-in runner adding a folder) is shown
// without the credentials an older runner left in its origin URL.
func TestSecfixRunnerMiscRepoAdminAnswerWithoutCredentials(t *testing.T) {
	repos := secfixRunnerMiscRepos()
	done := clampRepoAdminDone(runnerwire.RepoAdminDone{ID: "a1", Repo: &repos[0],
		Inspect: &runnerwire.RepoInspect{Path: "/code/app", Repo: &repos[1]}})
	raw, _ := json.Marshal(done)
	if strings.Contains(string(raw), secfixRunnerMiscToken) {
		t.Fatalf("answer carries the token: %s", raw)
	}
	if done.Repo.Remote != secfixRunnerMiscWant[0] || done.Inspect.Repo.Remote != secfixRunnerMiscWant[1] {
		t.Fatalf("answer = %+v %+v", done.Repo, done.Inspect.Repo)
	}
}
