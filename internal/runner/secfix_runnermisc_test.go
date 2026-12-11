package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"nodevas/internal/runnerwire"
)

// secfixRunnerMiscToken is a made-up GitHub token, as a CI-style clone puts
// one in its origin URL.
const secfixRunnerMiscToken = "ghp_SECFIXRUNNERMISC0123456789abcdefAB"

// secfixRunnerMiscOrigin is an origin URL carrying secfixRunnerMiscToken.
const secfixRunnerMiscOrigin = "https://x-access-token:" + secfixRunnerMiscToken + "@github.com/org/repo.git"

// S4: the repo a runner adds, and every hello after, carries the origin URL
// without the credentials in it.
func TestSecfixRunnerMiscInspectRepoDropsCredentials(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	gitOut(t, dir, "init", "-q")
	gitOut(t, dir, "remote", "add", "origin", secfixRunnerMiscOrigin)

	repo, err := InspectRepo(context.Background(), SystemCommands{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if repo.Remote != "https://github.com/org/repo.git" {
		t.Fatalf("stored remote = %q", repo.Remote)
	}
	cfg := &Config{}
	if err := cfg.AddRepo(repo); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(helloInfo(cfg, nil, nil))
	if strings.Contains(string(raw), secfixRunnerMiscToken) {
		t.Fatalf("hello carries the token: %s", raw)
	}
}

// S4: a remote an older runner saved with its credentials does not reach
// the hub either; scp-like and plain remotes go as they are.
func TestSecfixRunnerMiscHelloCleansSavedRemotes(t *testing.T) {
	cfg := &Config{Repos: []runnerwire.Repo{
		{ID: "r1", Name: "a", Remote: secfixRunnerMiscOrigin},
		{ID: "r2", Name: "b", Remote: "https://oauth2:" + secfixRunnerMiscToken + "@gitlab.example/o/r.git"},
		{ID: "r3", Name: "c", Remote: "https://" + secfixRunnerMiscToken + "@github.com/o/r.git"},
		{ID: "r4", Name: "d", Remote: "ssh://git:" + secfixRunnerMiscToken + "@example.test/o/r.git"},
		{ID: "r5", Name: "e", Remote: "git@github.com:o/r.git"},
		{ID: "r6", Name: "f", Remote: "https://github.com/o/r.git"},
	}}
	want := []string{
		"https://github.com/org/repo.git",
		"https://gitlab.example/o/r.git",
		"https://github.com/o/r.git",
		"ssh://example.test/o/r.git",
		"git@github.com:o/r.git",
		"https://github.com/o/r.git",
	}
	repos := helloInfo(cfg, nil, nil).Repos
	if len(repos) != len(want) {
		t.Fatalf("hello repos = %+v", repos)
	}
	for i, repo := range repos {
		if repo.Remote != want[i] {
			t.Errorf("%s: hello remote = %q, want %q", repo.ID, repo.Remote, want[i])
		}
	}
	if cfg.Repos[0].Remote != secfixRunnerMiscOrigin {
		t.Fatalf("the hello changed the settings: %q", cfg.Repos[0].Remote)
	}
}

// S4: adding a repo from the app (built-in runner) answers and saves the
// origin URL without its credentials, and answers about a repo saved with
// them (already added, test command, removed) leave them out too.
func TestSecfixRunnerMiscRepoAdminDropsCredentials(t *testing.T) {
	e := newAdminEnv(t)
	dir := e.folder(t, "app", map[string]string{"README": "hi\n"})
	gitOut(t, dir, "init", "-q")
	gitOut(t, dir, "remote", "add", "origin", secfixRunnerMiscOrigin)
	leaks := func(what string, done runnerwire.RepoAdminDone) {
		t.Helper()
		raw, _ := json.Marshal(done)
		if strings.Contains(string(raw), secfixRunnerMiscToken) {
			t.Fatalf("%s answer carries the token: %s", what, raw)
		}
	}

	inspect := e.do(t, runnerwire.RepoAdminRequest{Op: runnerwire.RepoAdminInspect, Path: dir})
	if inspect.done.Inspect == nil || inspect.done.Inspect.Repo == nil {
		t.Fatalf("inspect = %+v", inspect.done)
	}
	leaks("inspect", inspect.done)
	added := e.do(t, runnerwire.RepoAdminRequest{Op: runnerwire.RepoAdminAdd, Path: dir})
	if added.done.Code != "" || added.done.Repo == nil || added.done.Repo.Remote != "https://github.com/org/repo.git" {
		t.Fatalf("add = %+v", added.done)
	}
	leaks("add", added.done)
	if saved, err := LoadConfig(e.path); err != nil || len(saved.Repos) != 1 || saved.Repos[0].Remote != "https://github.com/org/repo.git" {
		t.Fatalf("saved %+v, %v", saved, err)
	}

	// As an older runner saved it.
	if _, err := e.c.updateConfig(func(cfg *Config) error {
		cfg.Repos[0].Remote = secfixRunnerMiscOrigin
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	id := e.c.cfg().Repos[0].ID
	leaks("inspect again", e.do(t, runnerwire.RepoAdminRequest{Op: runnerwire.RepoAdminInspect, Path: dir}).done)
	leaks("add again", e.do(t, runnerwire.RepoAdminRequest{Op: runnerwire.RepoAdminAdd, Path: dir}).done)
	leaks("set test", e.do(t, runnerwire.RepoAdminRequest{Op: runnerwire.RepoAdminSetTest, RepoID: id, TestCommand: "go test ./..."}).done)
	removed := e.do(t, runnerwire.RepoAdminRequest{Op: runnerwire.RepoAdminRemove, RepoID: id})
	if removed.done.Code != "" || removed.done.Repo == nil {
		t.Fatalf("remove = %+v", removed.done)
	}
	leaks("remove", removed.done)
}

// S4: a review offer for a pull request of another repository is declined
// with what origin names, and that goes to the hub: without the origin's
// credentials, even in a form Go's URL parser refuses but git still logs in
// with (extra slashes, a password with '^', '{' or a bare '%').
func TestSecfixRunnerMiscPRDeclineHidesOriginCredentials(t *testing.T) {
	env := startReviewRunner(t, nil)
	env.hub.hello()
	for i, origin := range []string{
		"https:///x-access-token:" + secfixRunnerMiscToken + "@github.com/o/r.git",
		"https://me:Pa^ss{" + secfixRunnerMiscToken + "}@github.com/o/r.git",
		"http://me:Pa%ss" + secfixRunnerMiscToken + "@github.com/o/r.git",
	} {
		gitT(t, env.repo, "remote", "set-url", "origin", origin)
		job := prJob("run-pr-origin-"+strconv.Itoa(i), runnerwire.JobReview, "review-approve:")
		job.PRURL = "https://github.com/o/other/pull/7"
		env.hub.offer(job)
		msg := env.hub.wait(job.RunID, runnerwire.TypeDecline)
		if strings.Contains(strings.ToLower(msg.Reason), strings.ToLower(secfixRunnerMiscToken)) {
			t.Errorf("origin %d: decline reason carries the token: %q", i, msg.Reason)
		}
		if !strings.Contains(msg.Reason, "(origin is github.com/o/r)") {
			t.Errorf("origin %d: decline reason %q", i, msg.Reason)
		}
	}
}

// secfixRunnerMiscOutcome waits for the runner's accept or decline of runID.
func secfixRunnerMiscOutcome(t *testing.T, env *jobEnv, runID string) runnerwire.Envelope {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		for _, msg := range env.hub.messages(runID) {
			if msg.Type == runnerwire.TypeAccept || msg.Type == runnerwire.TypeDecline {
				return msg
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("run %s: neither accepted nor declined", runID)
	return runnerwire.Envelope{}
}

// S16: review, plan and judge runs are read only, so headless only. An
// interactive one (which the hub never sends) is declined before anyone is
// asked and before a terminal starts.
func TestSecfixRunnerMiscInteractiveReadOnlyDeclined(t *testing.T) {
	asked := make(chan Offer, 8)
	env, started := startInteractiveRunner(t, func(c *Client) {
		c.Accepter = acceptFunc(func(_ context.Context, o Offer) (bool, string) {
			asked <- o
			return false, ReasonDeclined
		})
	})
	env.hub.hello()
	if !ptySupported() {
		t.Skip("no terminal on this OS")
	}
	review := prJob("run-int-review", runnerwire.JobReview, "review-approve:")
	plan := testJob("run-int-plan", "ok: plan it")
	plan.Kind = runnerwire.JobPlan
	judge := testJob("run-int-judge", "ok: judge it")
	judge.Kind, judge.Role = runnerwire.JobJudge, "qa"
	judge.Acceptance = []runnerwire.AcceptanceItem{{ID: "a1", Text: "it works"}}
	for _, job := range []runnerwire.Job{review, plan, judge} {
		job.Mode = runnerwire.ModeInteractive
		env.hub.offer(job)
		got := secfixRunnerMiscOutcome(t, env, job.RunID)
		if got.Type != runnerwire.TypeDecline || got.Code != runnerwire.DeclineOther || !strings.Contains(got.Reason, "headless") {
			t.Errorf("%s: interactive %s = %s %q (%s)", job.RunID, job.Kind, got.Type, got.Reason, got.Code)
		}
	}
	select {
	case o := <-asked:
		t.Fatalf("an interactive %s offer was put to the owner as read only", o.Job.Kind)
	default:
	}
	select {
	case <-started:
		t.Fatal("a terminal started for a read-only run")
	default:
	}
}

// S25: a run's page gets an opaque origin (no cookies or storage of the
// loopback name it is served on), and what it needs to keep working: its own
// files load from that opaque origin, its forms' handlers and dialogs run.
func TestSecfixRunnerMiscPreviewIsSandboxed(t *testing.T) {
	f := newPreviewFixture(t)
	writeFile(t, f.folder, "app.js", []byte("console.log(1)"))
	token := f.grant(t, previewRun)
	for _, target := range []string{"/p/" + token + "/index.html", "/p/" + token + "/app.js", "/p/" + token + "/missing.html"} {
		rec := f.get(http.MethodGet, target, nil)
		directives := map[string][]string{}
		for _, part := range strings.Split(rec.Header().Get("Content-Security-Policy"), ";") {
			fields := strings.Fields(part)
			if len(fields) > 0 {
				directives[fields[0]] = fields[1:]
			}
		}
		sandbox, ok := directives["sandbox"]
		if !ok {
			t.Fatalf("%s: no sandbox in CSP %q", target, rec.Header().Get("Content-Security-Policy"))
		}
		for _, want := range []string{"allow-scripts", "allow-forms", "allow-modals", "allow-popups"} {
			if !slices.Contains(sandbox, want) {
				t.Errorf("%s: sandbox %q lacks %s", target, sandbox, want)
			}
		}
		for _, never := range []string{"allow-same-origin", "allow-top-navigation"} {
			if slices.Contains(sandbox, never) {
				t.Errorf("%s: sandbox %q has %s", target, sandbox, never)
			}
		}
		// 'self' is the page's own address however a browser reads it for
		// an opaque origin.
		port := strconv.Itoa(f.srv.port())
		for _, directive := range []string{"script-src", "style-src", "img-src", "connect-src"} {
			for _, origin := range []string{"http://localhost:" + port, "http://127.0.0.1:" + port} {
				if !slices.Contains(directives[directive], origin) {
					t.Errorf("%s: %s %q lacks %s", target, directive, directives[directive], origin)
				}
			}
		}
		if got := rec.Header().Get("Cross-Origin-Resource-Policy"); got != "cross-origin" {
			t.Errorf("%s: Cross-Origin-Resource-Policy = %q", target, got)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
			t.Errorf("%s: Access-Control-Allow-Origin = %q", target, got)
		}
		if rec.Header().Get("Access-Control-Allow-Credentials") != "" {
			t.Errorf("%s: credentials allowed", target)
		}
	}
}
