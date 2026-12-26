package guard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// repoAt makes a real git repository on main with one commit.
func repoAt(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"-c", "user.email=t@example.invalid", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "start"},
	} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	return dir
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func edit(path string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"file_path": path})
	return b
}

func bash(cmd string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"command": cmd})
	return b
}

func newGuard(t *testing.T) *Guard {
	return &Guard{Dir: t.TempDir(), Thread: "1766500000.000100"}
}

func TestACleanRepoOnMainIsOwnedAndStaysSo(t *testing.T) {
	r := repoAt(t, filepath.Join(t.TempDir(), "r"))
	g := newGuard(t)
	if why, deny := g.Check("Edit", edit(filepath.Join(r, "a.txt")), r); deny {
		t.Fatalf("first edit denied: %s", why)
	}
	os.WriteFile(filepath.Join(r, "a.txt"), []byte("x"), 0o644) // now dirty by the thread's own hand
	if why, deny := g.Check("Write", edit(filepath.Join(r, "b.txt")), r); deny {
		t.Fatalf("second edit denied: %s", why)
	}
	if why, deny := g.Check("Bash", bash("git switch -c fix-x && git commit -am x"), r); deny {
		t.Fatalf("branch and commit denied: %s", why)
	}
	git(t, r, "switch", "-q", "-c", "fix-x")
	if why, deny := g.Check("Bash", bash("git push -u origin fix-x"), r); deny {
		t.Fatalf("its own branch denied: %s", why)
	}
}

func TestADirtyRepoIsLeftAlone(t *testing.T) {
	r := repoAt(t, filepath.Join(t.TempDir(), "r"))
	os.WriteFile(filepath.Join(r, "operator-notes.txt"), []byte("x"), 0o644)
	g := newGuard(t)
	why, deny := g.Check("Edit", edit(filepath.Join(r, "a.txt")), r)
	if !deny || !strings.Contains(why, "changes this Slack thread did not make") || !strings.Contains(why, "operator-notes.txt") {
		t.Fatalf("got %q, %v", why, deny)
	}
}

func TestVaultFilesDoNotMakeARepoDirty(t *testing.T) {
	r := repoAt(t, filepath.Join(t.TempDir(), "r"))
	os.MkdirAll(filepath.Join(r, "group_vars", "all"), 0o755)
	os.WriteFile(filepath.Join(r, "group_vars", "all", "vault.yml"), []byte("not a secret"), 0o600)
	os.MkdirAll(filepath.Join(r, ".openbao"), 0o700)
	os.WriteFile(filepath.Join(r, ".openbao", "h-shares.json"), []byte("{}"), 0o600)
	if why, deny := newGuard(t).Check("Edit", edit(filepath.Join(r, "hosts.yml")), r); deny {
		t.Fatalf("denied: %s", why)
	}
}

func TestABranchTheThreadDidNotMakeIsLeftAlone(t *testing.T) {
	r := repoAt(t, filepath.Join(t.TempDir(), "r"))
	git(t, r, "switch", "-q", "-c", "operators-branch")
	why, deny := newGuard(t).Check("Bash", bash("git commit --allow-empty -m x"), r)
	if !deny || !strings.Contains(why, `"operators-branch"`) {
		t.Fatalf("got %q, %v", why, deny)
	}
}

func TestAnOwnedRepoMovedToAnotherBranchIsLeftAlone(t *testing.T) {
	r := repoAt(t, filepath.Join(t.TempDir(), "r"))
	g := newGuard(t)
	if _, deny := g.Check("Edit", edit(filepath.Join(r, "a")), r); deny {
		t.Fatal("first edit denied")
	}
	git(t, r, "switch", "-q", "-c", "made-at-the-terminal")
	if why, deny := g.Check("Edit", edit(filepath.Join(r, "a")), r); !deny || !strings.Contains(why, "now on branch") {
		t.Fatalf("got %q, %v", why, deny)
	}
}

func TestReadsAndFilesOutsideRepositoriesAreNotGuarded(t *testing.T) {
	r := repoAt(t, filepath.Join(t.TempDir(), "r"))
	git(t, r, "switch", "-q", "-c", "operators-branch")
	g := newGuard(t)
	for _, c := range []string{"git status && git log -3", "git diff HEAD~1", "git branch --show-current", "git -C . fetch", "ls -la"} {
		if why, deny := g.Check("Bash", bash(c), r); deny {
			t.Errorf("%q denied: %s", c, why)
		}
	}
	if why, deny := g.Check("Write", edit("/tmp/scratch-note.txt"), r); deny {
		t.Errorf("a file outside any repository denied: %s", why)
	}
}

func TestTheGitCommandsAreFoundWhereTheyRun(t *testing.T) {
	got := gitChanges(`cd /srv/dvnt/a && git add -A && git -C ../b commit -m "x"; GIT_EDITOR=true git rebase main | cat; echo git push`, "/srv/dvnt")
	want := []change{{dir: "/srv/dvnt/a"}, {dir: "/srv/dvnt/b"}, {dir: "/srv/dvnt/a"}}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if nb := gitChanges("git checkout -b fix-1 origin/main", "/x"); len(nb) != 1 || nb[0].newBranch != "fix-1" {
		t.Fatalf("new branch: %v", nb)
	}
}

func TestShellWritesAreGuardedAsEdits(t *testing.T) {
	r := repoAt(t, filepath.Join(t.TempDir(), "r"))
	git(t, r, "switch", "-q", "-c", "operators-branch")
	out := t.TempDir() // not a repository
	g := newGuard(t)
	denied := []string{
		"echo >> " + filepath.Join(r, "README.md"),
		"cd " + r + " && echo x > notes.txt",
		"printf x>" + filepath.Join(r, "a"),
		"date | tee -a " + filepath.Join(r, "log.txt"),
		"sed -i 's/a/b/' " + filepath.Join(r, "a.txt"),
		"perl -pi -e 's/a/b/' " + filepath.Join(r, "a.txt"),
		"cp /etc/hostname " + filepath.Join(r, "h"),
		"mv " + filepath.Join(out, "x") + " " + filepath.Join(r, "x"),
		"rm -f " + filepath.Join(r, "a.txt"),
		"touch " + filepath.Join(r, "new"),
		"cd " + r + " && echo ok 2>&1 && mkdir sub",
	}
	for _, c := range denied {
		if why, deny := g.Check("Bash", bash(c), out); !deny || !strings.Contains(why, "operators-branch") {
			t.Errorf("%q: got %q, %v", c, why, deny)
		}
	}
	allowed := []string{
		"cd " + r + " && git status 2>/dev/null && ls -la",
		"cd " + r + " && git log 2>&1 | head",
		"cat " + filepath.Join(r, "a.txt") + " > " + filepath.Join(out, "copy"),
		"cp " + filepath.Join(r, "a.txt") + " " + filepath.Join(out, "copy"),
		"echo x | tee " + filepath.Join(out, "t") + " >/dev/null",
		"sed -n 1,5p " + filepath.Join(r, "a.txt"),
		"grep -r foo " + r,
	}
	for _, c := range allowed {
		if why, deny := g.Check("Bash", bash(c), out); deny {
			t.Errorf("%q: denied: %s", c, why)
		}
	}
}

func TestTakeOverAdoptsTheWorkAsItStands(t *testing.T) {
	root := t.TempDir()
	r, clean := repoAt(t, filepath.Join(root, "r")), repoAt(t, filepath.Join(root, "clean"))
	git(t, r, "switch", "-q", "-c", "operators-branch")
	os.WriteFile(filepath.Join(r, "half-done.txt"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(r, "vault.yml"), []byte("not a secret"), 0o600)
	g := newGuard(t)
	if _, deny := g.Check("Edit", edit(filepath.Join(r, "a")), r); !deny {
		t.Fatal("allowed before the take over")
	}
	notes, err := g.Adopt(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 1 || notes[0] != "r on operators-branch (1 uncommitted)" {
		t.Fatalf("notes = %q", notes)
	}
	for _, c := range []string{"git commit -am x", "git push", "git switch main"} {
		if why, deny := g.Check("Bash", bash(c), r); deny {
			t.Errorf("%q denied after the take over: %s", c, why)
		}
	}
	if why, deny := g.Check("Edit", edit(filepath.Join(clean, "a")), r); deny {
		t.Errorf("the clean repository denied: %s", why)
	}
	other := &Guard{Dir: g.Dir, Thread: "1766500000.000200"}
	if _, deny := other.Check("Edit", edit(filepath.Join(r, "a")), r); !deny {
		t.Error("another thread may change it too")
	}
	git(t, r, "stash", "-q", "-u")
	git(t, r, "switch", "-q", "-c", "made-later-at-the-terminal")
	if _, deny := g.Check("Bash", bash("git commit --allow-empty -m x"), r); !deny {
		t.Error("a branch made after the take over is the thread's")
	}
}

func TestACleanRepoLeftOnAMergedBranchMayBeMovedOff(t *testing.T) {
	r := repoAt(t, filepath.Join(t.TempDir(), "r"))
	git(t, r, "switch", "-q", "-c", "merged-long-ago")
	for _, c := range []string{"git commit --allow-empty -m x", "git switch -f main", "git switch -C merged-long-ago",
		"git checkout -- main", "git switch other", "git switch main && git pull", "git push"} {
		if _, deny := newGuard(t).Check("Bash", bash(c), r); !deny {
			t.Errorf("%q allowed", c)
		}
	}
	g := newGuard(t)
	if why, deny := g.Check("Bash", bash("git switch main"), r); deny {
		t.Fatalf("moving to main denied: %s", why)
	}
	if _, deny := g.Check("Edit", edit(filepath.Join(r, "a")), r); !deny {
		t.Fatal("moving off made the branch the thread's")
	}
	if why, deny := g.Check("Bash", bash("git switch -c mine main"), r); deny {
		t.Fatalf("a new branch denied: %s", why)
	}
	git(t, r, "switch", "-q", "-c", "mine", "main")
	if why, deny := g.Check("Edit", edit(filepath.Join(r, "a")), r); deny {
		t.Fatalf("its own new branch denied: %s", why)
	}
}

func TestADirtyRepoMayNotBeMovedOff(t *testing.T) {
	r := repoAt(t, filepath.Join(t.TempDir(), "r"))
	git(t, r, "switch", "-q", "-c", "operators-branch")
	os.WriteFile(filepath.Join(r, "half-done.txt"), []byte("x"), 0o644)
	for _, c := range []string{"git switch main", "git checkout -b mine"} {
		if _, deny := newGuard(t).Check("Bash", bash(c), r); !deny {
			t.Errorf("%q allowed on uncommitted work", c)
		}
	}
}
