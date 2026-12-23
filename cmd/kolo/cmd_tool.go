package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Kolonnade/Agora/internal/mcp"
)

const helpTool = `usage: kolo tool --list [--json]
       kolo tool <name> --describe
       kolo tool <name> [--args JSON | --args-file FILE|-]

Runs any of Agora's MCP tools this key's scopes allow, through the same
handler as kolo mcp: its arguments are checked against the tool's schema,
and the same scopes apply. It prints the tool's answer; a tool error
exits 1.

  kolo tool --list                    every tool, with its first sentence
  kolo tool get_usage --describe      its description and parameters
  kolo tool get_usage --args '{"period": "24h", "group_by": "agent"}'
  echo '{"room": "general"}' | kolo tool read_room --args-file -
`

func cmdTool(a *app, args []string) error {
	f := newFlags("tool")
	list := f.Bool("list", false, "list the tools")
	describe := f.Bool("describe", false, "show the tool's description and parameters")
	asJSON := f.Bool("json", false, "with --list: JSON")
	argStr := f.String("args", "", "the arguments as a JSON object")
	argFile := f.String("args-file", "", "read the arguments from this file (- for stdin)")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if !*list && len(pos) == 0 {
		return usagef("name a tool, or --list")
	}
	if len(pos) > 1 {
		return usagef("unexpected argument %q", pos[1])
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	ctx := a.ctx
	scopes, err := mcp.Scopes(ctx, c.Caller(), "")
	if err != nil {
		return err
	}
	cs, done, err := toolSession(ctx, mcp.BuildWithOptions(c.Caller(), scopes, "kolo", nil))
	if err != nil {
		return err
	}
	defer done()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		return err
	}
	byName := map[string]*sdk.Tool{}
	for _, t := range res.Tools {
		byName[t.Name] = t
	}
	if *list {
		sort.Slice(res.Tools, func(i, j int) bool { return res.Tools[i].Name < res.Tools[j].Name })
		if *asJSON {
			type row struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			}
			var rows []row
			for _, t := range res.Tools {
				rows = append(rows, row{t.Name, t.Description})
			}
			return json.NewEncoder(a.stdout).Encode(rows)
		}
		for _, t := range res.Tools {
			a.printf("%-28s %s\n", t.Name, firstSentence(t.Description))
		}
		return nil
	}
	name := pos[0]
	t, ok := byName[name]
	if !ok {
		return fmt.Errorf("no tool %q for this key (kolo tool --list)", name)
	}
	if *describe {
		b, _ := json.MarshalIndent(t.InputSchema, "", "  ")
		a.printf("%s\n\n%s\n\nparameters:\n%s\n", t.Name, t.Description, b)
		return nil
	}
	raw := []byte(*argStr)
	switch {
	case *argStr != "" && *argFile != "":
		return usagef("--args or --args-file, not both")
	case *argFile == "-":
		if raw, err = io.ReadAll(a.stdin); err != nil {
			return err
		}
	case *argFile != "":
		if raw, err = os.ReadFile(*argFile); err != nil {
			return err
		}
	}
	var in map[string]any
	if s := strings.TrimSpace(string(raw)); s != "" {
		if err := json.Unmarshal([]byte(s), &in); err != nil {
			return usagef("the arguments must be a JSON object: %v", err)
		}
	}
	out, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: in})
	if err != nil {
		return err
	}
	for _, ct := range out.Content {
		if tc, ok := ct.(*sdk.TextContent); ok {
			if json.Valid([]byte(tc.Text)) {
				a.writeJSON([]byte(tc.Text))
			} else {
				a.printf("%s\n", tc.Text)
			}
		}
	}
	if out.IsError {
		return errors.New(name + " failed")
	}
	return nil
}

// toolSession connects a client to srv in-process.
func toolSession(ctx context.Context, srv *sdk.Server) (*sdk.ClientSession, func(), error) {
	ct, st := sdk.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		return nil, nil, err
	}
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "kolo-tool"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		ss.Close()
		return nil, nil, err
	}
	return cs, func() { cs.Close(); ss.Close() }, nil
}

func firstSentence(s string) string {
	for i := 0; i+1 < len(s); i++ {
		if s[i] == '.' && s[i+1] == ' ' {
			return s[:i+1]
		}
	}
	return s
}
