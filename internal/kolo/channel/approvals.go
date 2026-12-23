package channel

// The owner's approval of a project's actions file (0230). The file comes
// with the checkout, so whoever can change the repository can change it,
// and its commands run outside any sandbox. kolo mcp therefore offers its
// actions only while the file is byte for byte the one the owner approved
// with kolo session allow, and compares it again right before an action
// runs. The profile's own file is in kolo's configuration directory and
// needs no approval.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/Kolonnade/Agora/internal/sessionaction"
)

const maxActionsFile = 1 << 20

// ActionApprovalsPath is the approvals file in kolo's configuration
// directory. Agents must not be able to write it.
func ActionApprovalsPath(configDir string) string {
	return filepath.Join(configDir, "action-approvals.json")
}

// ActionApproval is the owner's approval of one checkout's actions file.
type ActionApproval struct {
	SHA256     string    `json:"sha256"`
	ApprovedAt time.Time `json:"approved_at"`
}

// ActionApprovals is the approvals file: checkouts by their real path.
type ActionApprovals struct {
	Checkouts map[string]ActionApproval `json:"checkouts"`
}

// LoadActionApprovals reads the approvals file; a missing file has none.
func LoadActionApprovals(path string) (*ActionApprovals, error) {
	a := &ActionApprovals{}
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		if err := json.Unmarshal(b, a); err != nil {
			return nil, fmt.Errorf("%s: %v", path, err)
		}
	}
	if a.Checkouts == nil {
		a.Checkouts = map[string]ActionApproval{}
	}
	return a, nil
}

// SaveActionApprovals writes the approvals file atomically, 0600.
func SaveActionApprovals(path string, a *ActionApprovals) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".action-approvals-*") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(append(b, '\n'))
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ActionsRoot is the folder whose .agora/actions.json a session working in
// dir offers: the top of its git checkout, or dir itself. It is a real
// path, as approvals are kept by.
func ActionsRoot(dir string) (string, error) {
	d, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if r := findCheckout(d); r != "" {
		d = r
	}
	return filepath.EvalSymlinks(d)
}

// ProjectActions is a checkout's actions file as it was read.
type ProjectActions struct {
	Root    string
	SHA256  string
	Actions []sessionaction.Action
}

// readProjectActions reads root's actions file: a regular file reached
// without symlinks inside the checkout. A checkout without one gives
// fs.ErrNotExist.
func readProjectActions(root string) (b []byte, sum string, err error) {
	rt, err := os.OpenRoot(root)
	if err != nil {
		return nil, "", err
	}
	defer rt.Close()
	for _, p := range []string{filepath.Dir(ActionsFile), ActionsFile} {
		fi, err := rt.Lstat(p)
		if err != nil {
			return nil, "", err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return nil, "", fmt.Errorf("%s is a symlink", p)
		}
	}
	// O_NONBLOCK: opening a FIFO must not hang the session.
	f, err := rt.OpenFile(ActionsFile, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil {
		return nil, "", err
	} else if !fi.Mode().IsRegular() {
		return nil, "", fmt.Errorf("%s is not a regular file", ActionsFile)
	}
	if b, err = io.ReadAll(io.LimitReader(f, maxActionsFile+1)); err != nil {
		return nil, "", err
	}
	if len(b) > maxActionsFile {
		return nil, "", errors.New("larger than 1 MB")
	}
	h := sha256.Sum256(b)
	return b, hex.EncodeToString(h[:]), nil
}

// ReadProjectActions reads and checks the actions file of the checkout at
// root (see ActionsRoot), whether approved or not.
func ReadProjectActions(root string) (*ProjectActions, error) {
	b, sum, err := readProjectActions(root)
	if err != nil {
		return nil, err
	}
	as, err := sessionaction.Parse(b)
	if err != nil {
		return nil, err
	}
	return &ProjectActions{Root: root, SHA256: sum, Actions: as}, nil
}

// Check reports whether the file with this SHA-256 in the checkout at root
// is the one the owner approved. The error says what to run.
func (a *ActionApprovals) Check(root, sum string) error {
	ap, ok := a.Checkouts[root]
	switch {
	case !ok:
		return errors.New("its actions are off until you approve the file. Read it, then run: " + AllowCommand(root))
	case ap.SHA256 != sum:
		return errors.New("it changed since you approved it, so its actions are off. Read it, then run: " + AllowCommand(root))
	}
	return nil
}

var plainPath = regexp.MustCompile(`^[A-Za-z0-9/._@+-]+$`)

// AllowCommand is the command that approves root's actions file, ready to
// paste into a shell.
func AllowCommand(root string) string {
	if !plainPath.MatchString(root) {
		root = "'" + strings.ReplaceAll(root, "'", `'\''`) + "'"
	}
	return "kolo session allow " + root
}
