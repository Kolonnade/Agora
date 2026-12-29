package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"strconv"
	"strings"
)

// treeSize is what a commit's tree takes when it is checked out: its files and
// folders, and the bytes of its files.
type treeSize struct{ entries, bytes int64 }

func (n treeSize) plus(m treeSize) treeSize {
	add := func(a, b int64) int64 { return min(a, math.MaxInt64/4) + min(b, math.MaxInt64/4) }
	return treeSize{add(n.entries, m.entries), add(n.bytes, m.bytes)}
}

const (
	treeMax   = 128 << 20 // the longest list of one folder
	treesMax  = 5_000_000 // different folders in all commits
	treeDepth = 2000      // folders in folders
)

// treeSizes measures trees. It reads each different folder once, however often a
// commit repeats it, so that a small file can't make it work long.
type treeSizes struct {
	trees, blobs *catFile
	idLen        int
	seen         map[string]treeSize
}

// newTreeSizes measures trees of the repository in dir, whose ids have idLen
// bytes, until ctx ends or close.
func newTreeSizes(ctx context.Context, dir string, env []string, idLen int) (*treeSizes, error) {
	t := &treeSizes{idLen: idLen, seen: map[string]treeSize{}}
	var err error
	if t.trees, err = newCatFile(ctx, dir, env, "--batch"); err != nil {
		return nil, err
	}
	if t.blobs, err = newCatFile(ctx, dir, env, "--batch-check"); err != nil {
		t.trees.close()
		return nil, err
	}
	return t, nil
}

func (t *treeSizes) close() { t.trees.close(); t.blobs.close() }

// of measures name, a commit's tree or a folder in it. The checkout may lack
// some objects (git clone --filter); those count as nothing.
func (t *treeSizes) of(name string, depth int) (treeSize, error) {
	if n, ok := t.seen[name]; ok {
		return n, nil
	}
	if depth > treeDepth {
		return treeSize{}, fmt.Errorf("a commit has more than %d folders in one another", treeDepth)
	}
	if len(t.seen) >= treesMax {
		return treeSize{}, fmt.Errorf("the commits have more than %d different folders", treesMax)
	}
	if _, err := io.WriteString(t.trees.in, name+"\n"); err != nil {
		return treeSize{}, err
	}
	kind, size, err := t.trees.head()
	if err != nil || kind == "" {
		return treeSize{}, err
	}
	if kind != "tree" || size > treeMax {
		return treeSize{}, fmt.Errorf("%s is a %s of %d bytes, not a folder", name, kind, size)
	}
	list := make([]byte, size+1)
	if _, err := io.ReadFull(t.trees.out, list); err != nil {
		return treeSize{}, err
	}
	var sum treeSize
	var folders, files []string
	for list = list[:size]; len(list) > 0; {
		mode, rest, _ := bytes.Cut(list, []byte(" "))
		_, rest, ok := bytes.Cut(rest, []byte{0})
		if !ok || len(rest) < t.idLen {
			return treeSize{}, fmt.Errorf("the folder %s is damaged", name)
		}
		id := hex.EncodeToString(rest[:t.idLen])
		list = rest[t.idLen:]
		sum.entries++
		switch strings.TrimLeft(string(mode), "0") {
		case "40000":
			folders = append(folders, id)
		case "160000": // a submodule: an empty folder
		default:
			files = append(files, id)
		}
	}
	// git answers while it is still being asked: neither side waits for the other.
	asked := make(chan error, 1)
	go func() {
		_, err := io.WriteString(t.blobs.in, strings.Join(files, "\n")+strings.Repeat("\n", min(len(files), 1)))
		asked <- err
	}()
	for range files {
		_, size, err := t.blobs.head()
		if err != nil {
			return treeSize{}, err
		}
		sum = sum.plus(treeSize{0, size})
	}
	if err := <-asked; err != nil {
		return treeSize{}, err
	}
	for _, f := range folders {
		n, err := t.of(f, depth+1)
		if err != nil {
			return treeSize{}, err
		}
		sum = sum.plus(n)
	}
	t.seen[name] = sum
	return sum, nil
}

// catFile is a git cat-file that answers one question after another.
type catFile struct {
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  *bufio.Reader
	stop context.CancelFunc
}

func newCatFile(ctx context.Context, dir string, env []string, how string) (*catFile, error) {
	ctx, stop := context.WithCancel(ctx)
	cmd := bringCmd(ctx, dir, env, "cat-file", how)
	in, err := cmd.StdinPipe()
	if err == nil {
		var out io.ReadCloser
		if out, err = cmd.StdoutPipe(); err == nil {
			if err = cmd.Start(); err == nil {
				return &catFile{cmd, in, bufio.NewReaderSize(out, 64<<10), stop}, nil
			}
		}
	}
	stop()
	return nil, err
}

func (c *catFile) close() { c.stop(); c.in.Close(); _ = c.cmd.Wait() }

// head reads "<id> <kind> <size>". An object that isn't there has no kind.
func (c *catFile) head() (kind string, size int64, err error) {
	l, err := c.out.ReadString('\n')
	if err != nil {
		return "", 0, fmt.Errorf("git cat-file stopped: %w", err)
	}
	f := strings.Fields(l)
	if len(f) == 2 && f[1] == "missing" {
		return "", 0, nil
	}
	if len(f) != 3 {
		return "", 0, errors.New("git cat-file gave an unexpected answer")
	}
	size, err = strconv.ParseInt(f[2], 10, 64)
	if err == nil && size < 0 {
		err = errors.New("git cat-file gave an unexpected size")
	}
	return f[1], size, err
}
