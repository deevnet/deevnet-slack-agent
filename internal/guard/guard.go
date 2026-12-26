// Package guard is the repository guard (the Slack Agent plan): a Slack
// session leaves alone any repository the operator left dirty or on a branch
// the session did not make.
//
// The first time a thread changes a repository (an edit, or a git command that
// changes it), the repository must be clean and on its main branch; the thread
// then owns it, and may change it while it stays on main or on a branch the
// thread made. Vault and shares files are left out of "clean": they are never
// touched from Slack (the refusals), and the inventory keeps some uncommitted.
//
// Two ways on from work the thread did not start. The operator's "take over"
// hands it every repository as it stands (Adopt). And a clean repository on
// another branch, such as one merged and left there, may always be moved to
// main or to a new branch, since nothing in it is lost.
//
// It guards against accidents, not against a Claude trying to get round it:
// a shell command is read for its cd's, its git commands, and the files it
// plainly writes (a redirection, tee, sed -i, cp, mv, rm, touch and the
// like), nothing more.
package guard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// ThreadEnv names the Slack thread a turn belongs to, set by the runner.
const ThreadEnv = "DEEVNET_SLACK_THREAD"

// Git runs git in dir and returns its output; a variable for tests.
var Git = func(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	out, err := cmd.Output()
	return string(out), err
}

// Guard checks steps for one thread, keeping what it owns in Dir.
type Guard struct {
	Dir    string // the state directory for the guard
	Thread string // the Slack thread
	mu     sync.Mutex
}

type owned struct {
	Repos map[string]*repo `json:"repos"`
}

type repo struct {
	Made []string `json:"made,omitempty"` // branches this thread created
}

var mains = []string{"main", "master"}

// secretPath matches the files left out of "clean" (as approval.Refuse does).
var secretPath = regexp.MustCompile(`(?i)vault[^/]*\.ya?ml$|(^|/)\.openbao/|shares[^/]*\.json$|-init\.json$`)

// Check decides whether a step may run. It returns why not, if not.
func (g *Guard) Check(tool string, input json.RawMessage, cwd string) (string, bool) {
	var in map[string]any
	_ = json.Unmarshal(input, &in)
	switch tool {
	case "Edit", "Write", "MultiEdit", "NotebookEdit":
		p, _ := in["file_path"].(string)
		if p == "" {
			p, _ = in["notebook_path"].(string)
		}
		if p == "" {
			return "", false
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(cwd, p)
		}
		return g.touch(filepath.Dir(p), "")
	case "Bash":
		cmd, _ := in["command"].(string)
		for _, c := range append(gitChanges(cmd, cwd), fileWrites(cmd, cwd)...) {
			if c.leaves && g.mayLeave(c.dir) {
				if err := g.made(c.dir, c.newBranch); err != nil {
					return "the repository guard could not record what this thread owns", true
				}
				continue
			}
			if why, deny := g.touch(c.dir, c.newBranch); deny {
				return why, true
			}
		}
	}
	return "", false
}

// made records a branch the thread creates in dir's repository. With none
// (a move to main) nothing is recorded: the next change is checked afresh.
func (g *Guard) made(dir, branch string) error {
	if branch == "" {
		return nil
	}
	top, err := Git(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	top = strings.TrimSpace(top)
	g.mu.Lock()
	defer g.mu.Unlock()
	o := g.load()
	r := o.Repos[top]
	if r == nil {
		r = &repo{}
		o.Repos[top] = r
	}
	if !slices.Contains(r.Made, branch) {
		r.Made = append(r.Made, branch)
	}
	return g.save(o)
}

// mayLeave reports whether dir's repository is clean and on a branch that is
// not main, so that moving off that branch loses nothing.
func (g *Guard) mayLeave(dir string) bool {
	top, err := Git(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return false
	}
	top = strings.TrimSpace(top)
	branch, err := Git(top, "branch", "--show-current")
	if err != nil || slices.Contains(mains, strings.TrimSpace(branch)) {
		return false
	}
	status, err := Git(top, "status", "--porcelain", "--untracked-files=all")
	return err == nil && len(dirtyPaths(status)) == 0
}

// Adopt gives the thread every repository directly under root as it stands,
// uncommitted changes and branch included: the operator handed their work
// over. It returns the ones that are not clean and on main, for the thread to
// be told of.
func (g *Guard) Adopt(root string) ([]string, error) {
	dirs, err := filepath.Glob(filepath.Join(root, "*", ".git"))
	if err != nil {
		return nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	o := g.load()
	var notes []string
	for _, d := range dirs {
		top, err := Git(filepath.Dir(d), "rev-parse", "--show-toplevel")
		if err != nil {
			continue
		}
		top = strings.TrimSpace(top)
		b, err := Git(top, "branch", "--show-current")
		if err != nil {
			continue
		}
		status, err := Git(top, "status", "--porcelain", "--untracked-files=all")
		if err != nil {
			continue
		}
		branch, dirty := strings.TrimSpace(b), len(dirtyPaths(status))
		r := o.Repos[top]
		if r == nil {
			r = &repo{}
			o.Repos[top] = r
		}
		onMain := slices.Contains(mains, branch)
		if branch != "" && !onMain && !slices.Contains(r.Made, branch) {
			r.Made = append(r.Made, branch)
		}
		if onMain && dirty == 0 {
			continue
		}
		note := filepath.Base(top) + " on " + branch
		if dirty > 0 {
			note += fmt.Sprintf(" (%d uncommitted)", dirty)
		}
		notes = append(notes, note)
	}
	return notes, g.save(o)
}

// touch checks a change in the repository holding dir; newBranch is a branch
// the change creates, recorded once allowed.
func (g *Guard) touch(dir, newBranch string) (string, bool) {
	top, err := Git(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", false // not in a repository: nothing to guard
	}
	top = strings.TrimSpace(top)
	branchOut, err := Git(top, "branch", "--show-current")
	if err != nil {
		return fmt.Sprintf("the repository guard could not read %s's branch", top), true
	}
	branch := strings.TrimSpace(branchOut)

	g.mu.Lock()
	defer g.mu.Unlock()
	o := g.load()
	r, mine := o.Repos[top]
	if !mine {
		if !slices.Contains(mains, branch) {
			return fmt.Sprintf("%s is on branch %q, which this Slack thread did not make", top, branch), true
		}
		status, err := Git(top, "status", "--porcelain", "--untracked-files=all")
		if err != nil {
			return fmt.Sprintf("the repository guard could not read %s's status", top), true
		}
		if dirty := dirtyPaths(status); len(dirty) > 0 {
			return fmt.Sprintf("%s has changes this Slack thread did not make (%s)", top, strings.Join(clipList(dirty, 3), ", ")), true
		}
		r = &repo{}
		o.Repos[top] = r
	} else if !slices.Contains(mains, branch) && !slices.Contains(r.Made, branch) {
		return fmt.Sprintf("%s is now on branch %q, which this Slack thread did not make", top, branch), true
	}
	if newBranch != "" && !slices.Contains(r.Made, newBranch) {
		r.Made = append(r.Made, newBranch)
	}
	if err := g.save(o); err != nil {
		return "the repository guard could not record what this thread owns", true
	}
	return "", false
}

func dirtyPaths(porcelain string) []string {
	var out []string
	for _, line := range strings.Split(porcelain, "\n") {
		if len(line) < 4 {
			continue
		}
		p := line[3:]
		if i := strings.Index(p, " -> "); i >= 0 {
			p = p[i+4:]
		}
		p = strings.Trim(p, `"`)
		if secretPath.MatchString(p) {
			continue
		}
		out = append(out, p)
	}
	return out
}

func clipList(l []string, n int) []string {
	if len(l) <= n {
		return l
	}
	return append(l[:n:n], fmt.Sprintf("and %d more", len(l)-n))
}

var safeThread = regexp.MustCompile(`^[0-9]{1,20}\.[0-9]{1,10}$`)

func (g *Guard) file() string { return filepath.Join(g.Dir, g.Thread+".json") }

func (g *Guard) load() *owned {
	o := &owned{Repos: map[string]*repo{}}
	if !safeThread.MatchString(g.Thread) {
		return o
	}
	b, err := os.ReadFile(g.file())
	if err == nil {
		_ = json.Unmarshal(b, o)
	}
	if o.Repos == nil {
		o.Repos = map[string]*repo{}
	}
	return o
}

func (g *Guard) save(o *owned) error {
	if !safeThread.MatchString(g.Thread) {
		return errors.New("no usable thread")
	}
	if err := os.MkdirAll(g.Dir, 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(o)
	tmp, err := os.CreateTemp(g.Dir, ".guard-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), g.file())
}

// Message is what Claude is told about a step the guard denies.
func Message(why string) string {
	return "The repository guard denied this: " + why + ". If the repository is clean and you need a branch of your " +
		"own, switch it to main or a new branch first, in a command of its own. Otherwise leave it alone, tell the " +
		"operator which repository and why, and that posting `take over` in this thread hands you their work as it " +
		"stands; carry on with anything else the request needs, or end your turn."
}

// Forget is for tests and for a thread that is over.
func (g *Guard) Forget() error {
	err := os.Remove(g.file())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

type change struct {
	dir       string
	newBranch string
	leaves    bool // only moves to main or a new branch
}

var splitter = regexp.MustCompile(`&&|\|\||[;|\n]`)

// gitChanges finds the git commands in a shell command that change a
// repository, each with the directory it runs in.
func gitChanges(cmd, cwd string) []change {
	var out []change
	dir := cwd
	for _, seg := range splitter.Split(cmd, -1) {
		w := strings.Fields(seg)
		if len(w) == 0 {
			continue
		}
		if w[0] == "cd" && len(w) > 1 {
			dir = resolve(dir, unquote(w[1]))
			continue
		}
		i := slices.Index(w, "git")
		if i < 0 || (i > 0 && !envAssigns(w[:i])) {
			continue
		}
		gdir, args := dir, w[i+1:]
		for len(args) > 0 && strings.HasPrefix(args[0], "-") {
			switch args[0] {
			case "-C":
				if len(args) > 1 {
					gdir = resolve(gdir, unquote(args[1]))
					args = args[1:]
				}
			case "-c":
				if len(args) > 1 {
					args = args[1:]
				}
			}
			args = args[1:]
		}
		if len(args) == 0 {
			continue
		}
		if nb, changes := changesRepo(args[0], args[1:]); changes {
			out = append(out, change{gdir, nb, leavesBranch(args[0], args[1:])})
		}
	}
	return out
}

// redirect finds a redirection's target: > and >>, with a descriptor or &
// before it. A target starting with & (2>&1) is a descriptor, not a file.
var redirect = regexp.MustCompile(`(?:^|[^<>])(?:[0-9]|&)?>>?\|?\s*([^\s;&|<>()&][^\s;&|<>()]*)`)

// writers are the commands that write the files they are given, and which
// of their plain arguments those are: all of them, or the last.
var writers = map[string]bool{
	"tee": true, "rm": true, "touch": true, "mkdir": true, "rmdir": true, "truncate": true, "chmod": true,
	"cp": false, "mv": false, "install": false, "ln": false, "rsync": false,
}

// fileWrites finds the files a shell command plainly writes, each as the
// directory it is in, so a write into a repository is guarded as an edit is.
func fileWrites(cmd, cwd string) []change {
	var out []change
	add := func(dir, p string) {
		if p = unquote(p); p != "" && p != "-" {
			out = append(out, change{dir: filepath.Dir(resolve(dir, p))})
		}
	}
	dir := cwd
	for _, seg := range splitter.Split(cmd, -1) {
		w := strings.Fields(seg)
		if len(w) == 0 {
			continue
		}
		if w[0] == "cd" && len(w) > 1 {
			dir = resolve(dir, unquote(w[1]))
			continue
		}
		for _, m := range redirect.FindAllStringSubmatch(seg, -1) {
			add(dir, m[1])
		}
		for len(w) > 0 && (w[0] == "sudo" || strings.Contains(w[0], "=")) {
			w = w[1:]
		}
		if len(w) < 2 {
			continue
		}
		var plain []string
		inPlace := false
		for _, a := range w[1:] {
			switch {
			case strings.HasPrefix(a, "--in-place"),
				len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.Contains(a[1:], "i"): // -i, -pi, -i.bak
				inPlace = true
			case strings.HasPrefix(a, ">"), strings.Contains(a, ">"):
				// a redirection, found above
			case !strings.HasPrefix(a, "-"):
				plain = append(plain, a)
			}
		}
		name := filepath.Base(w[0])
		switch all, ok := writers[name]; {
		case ok && all:
			for _, p := range plain {
				add(dir, p)
			}
		case ok && len(plain) > 0:
			add(dir, plain[len(plain)-1])
		case (name == "sed" || name == "perl") && inPlace && len(plain) > 1:
			add(dir, plain[len(plain)-1])
		}
	}
	return out
}

var readOnly = []string{"status", "log", "diff", "show", "fetch", "ls-files", "rev-parse", "blame", "grep",
	"describe", "shortlog", "cat-file", "ls-tree", "ls-remote", "config", "remote", "help", "version", "reflog", "for-each-ref", "name-rev", "rev-list", "check-ignore"}

// changesRepo reports whether a git subcommand changes the repository, and a
// branch it creates.
func changesRepo(sub string, args []string) (string, bool) {
	if slices.Contains(readOnly, sub) {
		return "", false
	}
	var plain []string
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			plain = append(plain, unquote(a))
		}
	}
	has := func(flags ...string) bool {
		for _, f := range flags {
			if slices.Contains(args, f) {
				return true
			}
		}
		return false
	}
	switch sub {
	case "branch":
		if has("-d", "-D", "-m", "-M", "-c", "-C", "--delete", "--move", "--copy") {
			return "", true
		}
		if len(plain) > 0 && !has("--list", "-l", "--contains", "--merged", "--no-merged", "--show-current") {
			return plain[0], true
		}
		return "", false
	case "switch":
		if has("-c", "-C", "--create") && len(plain) > 0 {
			return plain[0], true
		}
	case "checkout":
		if has("-b", "-B") && len(plain) > 0 {
			return plain[0], true
		}
	}
	return "", true // anything else may change it
}

// leavesBranch reports whether a git command does nothing but move to main or
// to a new branch, without force: `git switch main`, `git switch -c x
// origin/main` and the checkout forms of the same.
func leavesBranch(sub string, args []string) bool {
	create := map[string]string{"switch": "-c", "checkout": "-b"}[sub]
	if create == "" {
		return false
	}
	var plain []string
	creates := false
	for _, a := range args {
		switch a = unquote(a); {
		case a == create:
			creates = true
		case a == "-q", a == "--quiet", a == "--no-track", strings.HasPrefix(a, "2>"):
		case strings.HasPrefix(a, "-"):
			return false
		default:
			plain = append(plain, a)
		}
	}
	if creates {
		return len(plain) == 1 || len(plain) == 2
	}
	return len(plain) == 1 && slices.Contains(mains, plain[0])
}

func envAssigns(w []string) bool {
	for _, x := range w {
		if !strings.Contains(x, "=") {
			return false
		}
	}
	return true
}

func unquote(s string) string { return strings.Trim(s, `"'`) }

func resolve(base, p string) string {
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(h, p[2:])
		}
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(base, p)
}
