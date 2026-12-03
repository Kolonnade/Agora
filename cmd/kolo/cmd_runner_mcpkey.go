package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
)

const helpRunnerMCPKey = `kolo runner mcp-key NAME [--delete]

Store the key (bearer token) of the MCP server NAME, connected to agents
with kolo config set --profile runner --runner-mcp-server JSON (0136). The
key is read from the terminal without echo, or from stdin
(pbpaste | kolo runner mcp-key mailbroker), and kept in mcp-keys.json
(mode 0600) in kolo's config folder, which agents' sandboxes hide (not the
login Keychain, which Claude runs can read). The runner sends it to the
server; agents never see it.
--delete forgets it. Reload the runner afterwards (kolo runner reload).`

func runnerMCPKey(a *app, args []string) error {
	f := newFlags("runner mcp-key")
	del := f.Bool("delete", false, "forget the key")
	pos, err := f.parse(args)
	if err != nil {
		return subHelp(a, err, helpRunnerMCPKey)
	}
	if len(pos) != 1 {
		return usagef("kolo runner mcp-key NAME: name the MCP server")
	}
	name := pos[0]
	if _, err := runner.ParseMCPServer(fmt.Sprintf(`{"name":%q,"url":"http://localhost/","agents":["x"]}`, name)); err != nil {
		return usagef("%v", err)
	}
	dir, err := config.Dir()
	if err != nil {
		return err
	}
	ks := config.MCPKeyStore(dir)
	acct := runner.MCPKeyAccount(name)
	if *del {
		if err := ks.Delete(acct); err != nil {
			return err
		}
		a.printf("Forgot the key of MCP server %s.\n", name)
		return nil
	}
	key, err := readSecretLine(a, fmt.Sprintf("Key for MCP server %s: ", name))
	if err != nil {
		return err
	}
	if err := config.ValidBearer(key); err != nil {
		return usagef("%v", err)
	}
	if err := ks.Set(acct, key); err != nil {
		return err
	}
	a.printf("Stored the key of MCP server %s (%s). Run kolo runner reload.\n", name, ks.Kind())
	return nil
}

// readSecretLine reads one line, without echo on a terminal.
func readSecretLine(a *app, prompt string) (string, error) {
	fi, tty := a.stdin.(*os.File)
	tty = tty && isTerminal(fi)
	if tty {
		fmt.Fprint(a.stderr, prompt)
		if err := stty(fi, "-echo"); err == nil {
			defer func() { _ = stty(fi, "echo"); fmt.Fprintln(a.stderr) }()
		}
	}
	line, err := bufio.NewReader(a.stdin).ReadString('\n')
	line = strings.TrimSpace(line)
	if line == "" {
		if err != nil {
			return "", fmt.Errorf("no key given: %v", err)
		}
		return "", fmt.Errorf("no key given")
	}
	return line, nil
}

func stty(f *os.File, arg string) error {
	c := exec.Command("stty", arg)
	c.Stdin = f
	return c.Run()
}
