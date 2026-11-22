package main

import (
	"bytes"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/Kolonnade/Agora/internal/kolo/runner"
)

// envNameRE finds NAME= at the start of a word.
var envNameRE = regexp.MustCompile(`(?:^|\s)([A-Za-z_][A-Za-z0-9_]*)=`)

// procSessionEnv lists the interactive agent session variables (Claude
// Code's messaging socket and session ids, and the like) in the environment
// of the process with this pid, read-only: /proc/<pid>/environ on Linux,
// ps -E on macOS (which shows a process's environment after its arguments).
func procSessionEnv(pid int) ([]string, error) {
	var names []string
	switch runtime.GOOS {
	case "linux":
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
		if err != nil {
			return nil, err
		}
		for _, kv := range bytes.Split(b, []byte{0}) {
			names = append(names, string(kv))
		}
		return runner.SessionVars(names), nil
	case "darwin":
		out, err := exec.Command("ps", "-E", "-ww", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
		if err != nil {
			return nil, err
		}
		return sessionVarsIn(string(out)), nil
	}
	return nil, nil
}

// sessionVarsIn finds NAME=value words in text and returns the session
// variables among them, sorted.
func sessionVarsIn(text string) []string {
	var env []string
	for _, m := range envNameRE.FindAllStringSubmatch(text, -1) {
		env = append(env, m[1]+"=")
	}
	return runner.SessionVars(env)
}

var (
	plistKeyRE   = regexp.MustCompile(`<key>([A-Za-z_][A-Za-z0-9_]*)</key>`)
	systemdEnvRE = regexp.MustCompile(`(?m)^\s*Environment=(.*)$`)
)

// serviceSessionEnv lists the session variables a launchd plist's
// EnvironmentVariables or a systemd unit's Environment= lines set.
func serviceSessionEnv(file string) []string {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var env []string
	if strings.HasSuffix(file, ".plist") {
		for _, m := range plistKeyRE.FindAllStringSubmatch(string(b), -1) {
			env = append(env, m[1]+"=")
		}
	} else {
		for _, m := range systemdEnvRE.FindAllStringSubmatch(string(b), -1) {
			for _, w := range strings.Fields(strings.ReplaceAll(m[1], `"`, " ")) {
				env = append(env, w)
			}
		}
	}
	return runner.SessionVars(env)
}

func mergeNames(a []string, b ...string) []string {
	for _, n := range b {
		if !slices.Contains(a, n) {
			a = append(a, n)
		}
	}
	slices.Sort(a)
	return a
}
