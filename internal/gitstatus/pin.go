package gitstatus

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Pin returns the variables that tell git which repository the checkout in
// dir has, an agent may have written to it: its own .git folder, or for a
// linked worktree the checkout's it belongs to. Git otherwise reads that from
// files the agent can change (.git/commondir), or takes the working tree
// itself for a repository when .git looks broken. It fails for a repository
// that isn't whole, or keeps a part of itself elsewhere through a link.
func Pin(dir string) ([]string, error) {
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	gd := filepath.Join(dir, ".git")
	fi, err := os.Lstat(gd)
	if err != nil {
		return nil, err
	}
	common := gd
	if !fi.IsDir() {
		// Only .git/worktrees/<name> of a repository, and .git/modules/<name>.
		b, err := readFile(gd)
		p, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
		if err != nil || !ok {
			return nil, fmt.Errorf("%s names no repository", gd)
		}
		if gd = strings.TrimSpace(p); !filepath.IsAbs(gd) {
			gd = filepath.Join(dir, gd)
		}
		if gd, err = filepath.EvalSymlinks(gd); err != nil {
			return nil, err
		}
		common = gd
		// The repository must know this checkout: an agent can write a .git
		// file that names any other of the owner's.
		if !leadsBack(gd, dir) {
			return nil, fmt.Errorf("%s isn't a checkout of the repository it names", dir)
		}
		if w := filepath.Dir(gd); filepath.Base(w) == "worktrees" && filepath.Base(filepath.Dir(w)) == ".git" {
			common = filepath.Dir(w)
		} else if !strings.Contains(gd, "/.git/modules/") {
			return nil, fmt.Errorf("%s has its repository in %s", dir, gd)
		}
	}
	if err := whole(gd, common); err != nil {
		return nil, err
	}
	return []string{"GIT_DIR=" + gd, "GIT_COMMON_DIR=" + common, "GIT_WORK_TREE=" + dir}, nil
}

// leadsBack reports whether the repository folder gd of a linked worktree or a
// submodule names the checkout dir as its own, as git writes it.
func leadsBack(gd, dir string) bool {
	if filepath.Base(filepath.Dir(gd)) == "worktrees" {
		b, err := readFile(filepath.Join(gd, "gitdir"))
		p := strings.TrimSpace(string(b))
		if err != nil || filepath.Base(p) != ".git" {
			return false
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(gd, p)
		}
		real, err := filepath.EvalSymlinks(filepath.Dir(p))
		return err == nil && real == dir
	}
	b, err := readFile(filepath.Join(gd, "config"))
	if err != nil {
		return false
	}
	for _, l := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(l, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), "worktree") {
			continue
		}
		p := strings.Trim(strings.TrimSpace(v), `"`)
		if !filepath.IsAbs(p) {
			p = filepath.Join(gd, p)
		}
		real, err := filepath.EvalSymlinks(p)
		return err == nil && real == dir
	}
	return false
}

// whole checks that a repository has its parts, and none of them is a link.
func whole(gd, common string) error {
	n := 0
	for _, d := range []struct {
		dir   string
		parts []string
	}{{gd, []string{"HEAD", "index", "logs"}}, {common, []string{"config", "packed-refs", "objects", "refs", "logs", "config.worktree", "shallow", "worktrees"}}} {
		for _, p := range d.parts {
			root := filepath.Join(d.dir, p)
			depth := strings.Count(root, "/")
			err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
				switch {
				case errors.Is(err, fs.ErrNotExist):
					return nil // a ref or an object that git replaces just now
				case err != nil:
					return err
				case e.Type()&fs.ModeSymlink != 0:
					return fmt.Errorf("%s is a link", p)
				case !e.IsDir() && !e.Type().IsRegular():
					return fmt.Errorf("%s is not a file", p)
				}
				if n++; n > 200000 {
					return errors.New("the repository has too many files to check")
				}
				// Loose objects by the thousand: their folders are enough.
				if e.IsDir() && strings.HasSuffix(root, "/objects") && len(filepath.Base(p)) == 2 && strings.Count(p, "/") == depth+1 {
					return fs.SkipDir
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
	}
	for p, folder := range map[string]bool{gd + "/HEAD": false, common + "/objects": true, common + "/refs": true} {
		if fi, err := os.Lstat(p); err != nil || fi.IsDir() != folder {
			return fmt.Errorf("%s is missing", p)
		}
	}
	return nil
}

// OwnObjects checks that the clone in dir, an agent's, is whole and has its
// objects in its own folder or in shared, and nowhere else.
func OwnObjects(dir, shared string) error {
	env, err := Pin(dir)
	if err != nil {
		return err
	}
	common := strings.TrimPrefix(env[1], "GIT_COMMON_DIR=")
	if b, err := readFile(filepath.Join(common, "commondir")); !errors.Is(err, fs.ErrNotExist) && (err != nil || strings.TrimSpace(string(b)) != "./") {
		return fmt.Errorf("%s has its repository elsewhere", dir)
	}
	return ownObjects(common, shared)
}

func ownObjects(common, shared string) error {
	b, err := readFile(filepath.Join(common, "objects", "info", "alternates"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(b) >= 64<<10 { // readFile's limit: there may be more
		return fmt.Errorf("%s has too long a list of other objects", common)
	}
	real, _ := filepath.EvalSymlinks(shared)
	for _, l := range strings.Split(string(b), "\n") {
		if l == "" {
			continue
		}
		if p, err := filepath.EvalSymlinks(l); shared == "" || real == "" || err != nil || !filepath.IsAbs(l) || p != real {
			return fmt.Errorf("%s takes objects from another repository", common)
		}
	}
	return nil
}

// onlyOwn checks that the repository env names has its objects and its refs in
// itself: settings and files an agent can write may lead git to another's.
func onlyOwn(ctx context.Context, bin, dir string, env []string) error {
	common := ""
	for _, e := range env {
		if d, ok := strings.CutPrefix(e, "GIT_COMMON_DIR="); ok {
			common = d
		}
	}
	if err := ownObjects(common, ""); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, bin, "config", "--includes", "--get-all", "extensions.refstorage")
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.Output()
	var ee *exec.ExitError
	if err != nil && !(errors.As(err, &ee) && ee.ExitCode() == 1) { // 1: not set
		return err
	}
	for _, v := range strings.Fields(string(out)) {
		if v != "files" && v != "reftable" {
			return fmt.Errorf("%s keeps its refs elsewhere", dir)
		}
	}
	return nil
}

// DefaultBranch is the branch origin/HEAD names in the checkout in dir, "" if
// that isn't known. No git runs.
func DefaultBranch(dir string) string {
	cfg := configFile(dir)
	if cfg == "" {
		return ""
	}
	r, err := os.OpenRoot(filepath.Dir(cfg)) // nothing outside the repository
	if err != nil {
		return ""
	}
	defer r.Close()
	b, err := readIn(r, "refs/remotes/origin/HEAD")
	if err != nil {
		return ""
	}
	ref, _ := strings.CutPrefix(strings.TrimSpace(string(b)), "ref: refs/remotes/origin/")
	if !ValidBranch(ref) || strings.HasPrefix(ref, "ref:") {
		return ""
	}
	return ref
}

// Command is git with args in the checkout in dir, which an agent may have
// written to: pinned to its repository (see Pin), and without the programs its
// settings name (see Guard).
func Command(ctx context.Context, dir string, args ...string) (*exec.Cmd, error) {
	env, err := Guard(ctx, "git", dir, os.Environ())
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "git", append(append([]string{}, gitArgs...), args...)...)
	cmd.Dir, cmd.Env = dir, env
	return cmd, nil
}

// CommonDir is the folder with the settings, refs and objects of the repository
// that env, from Pin, names.
func CommonDir(env []string) string {
	for _, v := range env {
		if d, ok := strings.CutPrefix(v, "GIT_COMMON_DIR="); ok {
			return d
		}
	}
	return ""
}

// Objects is the folder with the objects of the checkout in dir, a linked
// worktree's too.
func Objects(dir string) (string, error) {
	env, err := Pin(dir)
	if err != nil {
		return "", err
	}
	return filepath.Join(CommonDir(env), "objects"), nil
}
