package runner

import (
	_ "embed"
	"encoding/json"
	"os/exec"
	"runtime"
	"slices"
	"strings"

	"github.com/Kolonnade/Karyatid/confine"
)

// The tool catalog (0151): ready-made tools.json entries for common tools,
// so an owner adds one by name (kolo runner tools add xcode) instead of
// working out its paths, sockets and hosts. An entry is only a starting
// point: once added it is the owner's, in their tools.json, to change.
// Nothing in the catalog applies until it is added and granted.

//go:embed toolcatalog.json
var catalogJSON []byte

// CatalogEntry is one ready-made tool.
type CatalogEntry struct {
	UserTool
	// OS are the systems it is for (runtime.GOOS values).
	OS []string `json:"os,omitempty"`
	// Bin is the program whose presence on PATH says it is installed.
	Bin string `json:"bin,omitempty"`
}

// Catalog is the ready-made tools for this system, in catalog order.
func Catalog() []CatalogEntry {
	var all []CatalogEntry
	if err := json.Unmarshal(catalogJSON, &all); err != nil {
		panic("toolcatalog.json: " + err.Error())
	}
	var out []CatalogEntry
	for _, e := range all {
		if len(e.OS) == 0 || slices.Contains(e.OS, runtime.GOOS) {
			out = append(out, e)
		}
	}
	return out
}

// CatalogTool is the ready-made tool of that name for this system.
func CatalogTool(name string) (CatalogEntry, bool) {
	for _, e := range Catalog() {
		if e.Name == name {
			return e, true
		}
	}
	return CatalogEntry{}, false
}

// Installed reports whether the tool looks installed here: its program is
// on PATH, or else its first folder exists.
func (e CatalogEntry) Installed(home string) bool {
	if e.Bin != "" {
		_, err := exec.LookPath(e.Bin)
		return err == nil
	}
	if len(e.Probe) > 0 && strings.HasPrefix(e.Probe[0], "~/") {
		return exists(confine.ExpandHome(e.Probe[0], home))
	}
	for _, ps := range [][]string{e.Read, e.Write, e.Sockets} {
		if len(ps) > 0 {
			return exists(confine.ExpandHome(ps[0], home))
		}
	}
	return false
}
