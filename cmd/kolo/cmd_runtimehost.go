package main

import (
	"os"

	"github.com/Kolonnade/Agora/internal/kolo/runtimehost"
)

// cmdRuntimeHost is `kolo runtime-host`, which kolo runner starts for each
// live runtime (0173); not a command people run.
func cmdRuntimeHost(a *app, args []string) error {
	f := newFlags("runtime-host")
	sock := f.String("socket", "", "the control socket's path, in a folder only you can open")
	if _, err := f.parse(args); err != nil {
		return err
	}
	if *sock == "" {
		return usagef("--socket is required")
	}
	if code := runtimehost.Run(*sock, a.stdout, a.stderr); code != 0 {
		os.Exit(code)
	}
	return nil
}
