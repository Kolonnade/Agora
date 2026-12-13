// Package memtree measures the memory of process trees for E4 (0168):
// resident set size from ps, and macOS's physical footprint (what Activity
// Monitor calls Memory) from footprint(1), summed over the given processes
// and all their descendants.
package memtree

import (
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// Result is a tree's memory.
type Result struct {
	Procs        int
	RSSKB        int64
	FootprintKB  int64
	ByName       map[string]int
	FootprintErr error
}

func (r Result) String() string {
	var names []string
	for n, c := range r.ByName {
		names = append(names, fmt.Sprintf("%s×%d", n, c))
	}
	return fmt.Sprintf("%d processes, RSS %.0f MB, footprint %.0f MB (%s)", r.Procs, float64(r.RSSKB)/1024, float64(r.FootprintKB)/1024, strings.Join(names, " "))
}

var footRE = regexp.MustCompile(`Footprint:\s+([\d.]+)\s+(KB|MB|GB|B)`)

// Measure sums the trees under roots.
func Measure(roots ...int) Result {
	out, _ := exec.Command("ps", "-A", "-o", "pid=,ppid=,rss=,comm=").Output()
	type proc struct {
		ppid int
		rss  int64
		comm string
	}
	procs := map[int]proc{}
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.Fields(l)
		if len(f) < 4 {
			continue
		}
		pid, _ := strconv.Atoi(f[0])
		ppid, _ := strconv.Atoi(f[1])
		rss, _ := strconv.ParseInt(f[2], 10, 64)
		comm := strings.Join(f[3:], " ")
		if i := strings.LastIndex(comm, "/"); i >= 0 {
			comm = comm[i+1:]
		}
		procs[pid] = proc{ppid, rss, comm}
	}
	in := map[int]bool{}
	for _, r := range roots {
		in[r] = true
	}
	for changed := true; changed; {
		changed = false
		for pid, p := range procs {
			if !in[pid] && in[p.ppid] {
				in[pid] = true
				changed = true
			}
		}
	}
	res := Result{ByName: map[string]int{}}
	for pid := range in {
		p, ok := procs[pid]
		if !ok {
			continue
		}
		res.Procs++
		res.RSSKB += p.rss
		res.ByName[p.comm]++
		fo, err := exec.Command("footprint", "-p", strconv.Itoa(pid)).CombinedOutput()
		if m := footRE.FindStringSubmatch(string(fo)); m != nil {
			v, _ := strconv.ParseFloat(m[1], 64)
			switch m[2] {
			case "B":
				v /= 1024
			case "MB":
				v *= 1024
			case "GB":
				v *= 1024 * 1024
			}
			res.FootprintKB += int64(v)
		} else if err != nil {
			res.FootprintErr = err
		}
	}
	return res
}
