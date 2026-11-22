// Package sessionaction is the shared model of a live session's named
// actions (0035): what a person defines locally for their own Claude Code
// (or Codex, OpenCode) session in .agora/actions.json, the part of it the
// session publishes to Agora, and the checks both sides run before an
// action is carried out.
//
// The server checks a call against the published action (who may call it,
// its arguments); kolo mcp checks it again against the local definition
// before anything runs or reaches the model. A command action is a fixed
// argument vector: arguments fill {name} placeholders inside single
// elements and never pass through a shell. A prompt action is a fixed
// template the session's model carries out.
package sessionaction

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits.
const (
	MaxActions     = 50
	MaxParams      = 16
	MaxArgLen      = 500
	MaxDescription = 300
	MaxPrompt      = 8000
	MaxCommand     = 64
	MaxTimeout     = 3600
	DefaultTimeout = 300
)

// Caller modes.
const (
	Owner       = "owner"
	OwnerAgents = "owner_agents"
	Handles     = "handles"
)

// Kinds.
const (
	KindCommand = "command"
	KindPrompt  = "prompt"
)

var (
	nameRE      = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	paramRE     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	handleRE    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)
	placeholder = regexp.MustCompile(`\{([a-z][a-z0-9_]{0,31})\}`)
	// destructive names an action that deploys, pushes or deletes: those
	// must be marked confirm.
	destructive = regexp.MustCompile(`(?i)(^|[^a-z])(deploy|release|publish|push|delete|remove|rm|destroy|drop|reset|force|purge|wipe|prune|rollback)([^a-z]|$)`)
)

// Callers says who may call an action: the owner only (the default), the
// owner and their hosted agents, or the owner and a list of handles. In
// JSON it is "owner", "owner_agents" or ["alex", "gideon"].
type Callers struct {
	Mode    string
	Handles []string
}

// MarshalJSON writes the string or list form.
func (c Callers) MarshalJSON() ([]byte, error) {
	switch c.Mode {
	case Handles:
		h := c.Handles
		if h == nil {
			h = []string{}
		}
		return json.Marshal(h)
	case "":
		return json.Marshal(Owner)
	}
	return json.Marshal(c.Mode)
}

// UnmarshalJSON reads the string or list form.
func (c *Callers) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		switch s {
		case "", Owner:
			*c = Callers{Mode: Owner}
		case OwnerAgents:
			*c = Callers{Mode: OwnerAgents}
		default:
			return fmt.Errorf("callers is \"owner\", \"owner_agents\" or a list of handles, not %q", s)
		}
		return nil
	}
	var hs []string
	if err := json.Unmarshal(b, &hs); err != nil {
		return errors.New("callers is \"owner\", \"owner_agents\" or a list of handles")
	}
	out := Callers{Mode: Handles}
	for _, h := range hs {
		h = strings.TrimPrefix(strings.TrimSpace(h), "@")
		if !handleRE.MatchString(h) {
			return fmt.Errorf("callers: %q is not a handle", h)
		}
		if !slices.Contains(out.Handles, strings.ToLower(h)) {
			out.Handles = append(out.Handles, strings.ToLower(h))
		}
	}
	if len(out.Handles) > 50 {
		return errors.New("callers lists at most 50 handles")
	}
	*c = out
	return nil
}

func (c Callers) mode() string {
	if c.Mode == "" {
		return Owner
	}
	return c.Mode
}

// Describe says who may call, in words.
func (c Callers) Describe() string {
	switch c.mode() {
	case OwnerAgents:
		return "the session's owner and their agents"
	case Handles:
		return "the session's owner and @" + strings.Join(c.Handles, ", @")
	}
	return "the session's owner only"
}

// Param is one typed parameter.
type Param struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"` // string, enum or bool
	Description string   `json:"description,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	// Pattern is a regular expression the whole value must match.
	Pattern  string `json:"pattern,omitempty"`
	Required bool   `json:"required,omitempty"`
	Default  string `json:"default,omitempty"`
	// AllowDash lets a string value start with "-" (off by default, so a
	// value can't become an option of the command).
	AllowDash bool `json:"allow_dash,omitempty"`
}

// Action is one action as defined locally.
type Action struct {
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Params      []Param `json:"params,omitempty"`
	// Exactly one of Command (an argument vector, never run by a shell)
	// and Prompt (a template for the session's model).
	Command []string `json:"command,omitempty"`
	Prompt  string   `json:"prompt,omitempty"`
	Callers Callers  `json:"callers,omitempty"`
	// Confirm: a person (the session's owner, signed in to Agora) approves
	// each call before it is delivered.
	Confirm        bool `json:"confirm,omitempty"`
	TimeoutSeconds int  `json:"timeout_seconds,omitempty"`
}

// Public is what a session publishes about an action: never the command
// or the prompt.
type Public struct {
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Kind        string  `json:"kind"`
	Params      []Param `json:"params"`
	Callers     Callers `json:"callers"`
	Confirm     bool    `json:"confirm"`
}

// Kind is command or prompt.
func (a Action) Kind() string {
	if len(a.Command) > 0 {
		return KindCommand
	}
	return KindPrompt
}

// Public is the published form.
func (a Action) Public() Public {
	p := a.Params
	if p == nil {
		p = []Param{}
	}
	return Public{Name: a.Name, Description: a.Description, Kind: a.Kind(), Params: p, Callers: Callers{Mode: a.Callers.mode(), Handles: a.Callers.Handles}, Confirm: a.Confirm}
}

// Timeout is the command's time limit in seconds.
func (a Action) Timeout() int {
	if a.TimeoutSeconds <= 0 {
		return DefaultTimeout
	}
	return min(a.TimeoutSeconds, MaxTimeout)
}

// File is the format of .agora/actions.json.
type File struct {
	Actions []Action `json:"actions"`
}

// Parse reads an actions file and checks every action.
func Parse(b []byte) ([]Action, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var f File
	if err := dec.Decode(&f); err != nil {
		return nil, err
	}
	if len(f.Actions) > MaxActions {
		return nil, fmt.Errorf("at most %d actions", MaxActions)
	}
	seen := map[string]bool{}
	for _, a := range f.Actions {
		if err := a.Validate(); err != nil {
			return nil, err
		}
		if seen[a.Name] {
			return nil, fmt.Errorf("action %q is defined twice", a.Name)
		}
		seen[a.Name] = true
	}
	return f.Actions, nil
}

func checkText(field, s string, max int) error {
	if utf8.RuneCountInString(s) > max {
		return fmt.Errorf("%s is at most %d characters", field, max)
	}
	return nil
}

func checkParams(ps []Param) error {
	if len(ps) > MaxParams {
		return fmt.Errorf("at most %d params", MaxParams)
	}
	seen := map[string]bool{}
	for _, p := range ps {
		if !paramRE.MatchString(p.Name) {
			return fmt.Errorf("param name %q: lower-case letters, digits and _", p.Name)
		}
		if seen[p.Name] {
			return fmt.Errorf("param %q is listed twice", p.Name)
		}
		seen[p.Name] = true
		if err := checkText("param "+p.Name+" description", p.Description, MaxDescription); err != nil {
			return err
		}
		switch p.Type {
		case "string":
			if len(p.Enum) > 0 {
				return fmt.Errorf("param %s: enum is for type enum", p.Name)
			}
		case "enum":
			if len(p.Enum) == 0 || len(p.Enum) > 50 {
				return fmt.Errorf("param %s: an enum lists 1 to 50 values", p.Name)
			}
			for _, v := range p.Enum {
				if err := plainValue(v, MaxArgLen, true); err != nil {
					return fmt.Errorf("param %s: enum value %q: %v", p.Name, v, err)
				}
			}
		case "bool":
			if len(p.Enum) > 0 || p.Pattern != "" {
				return fmt.Errorf("param %s: a bool has no enum or pattern", p.Name)
			}
		default:
			return fmt.Errorf("param %s: type is string, enum or bool", p.Name)
		}
		if p.Pattern != "" {
			if len(p.Pattern) > 300 {
				return fmt.Errorf("param %s: pattern is at most 300 characters", p.Name)
			}
			if _, err := regexp.Compile(`^(?:` + p.Pattern + `)$`); err != nil {
				return fmt.Errorf("param %s: pattern: %v", p.Name, err)
			}
		}
		if p.Default != "" {
			if _, err := checkArg(p, p.Default); err != nil {
				return fmt.Errorf("param %s: default: %v", p.Name, err)
			}
		}
	}
	return nil
}

// Validate checks a local definition.
func (a Action) Validate() error {
	if !nameRE.MatchString(a.Name) {
		return fmt.Errorf("action name %q: lower-case letters, digits and -, starting with a letter, at most 40", a.Name)
	}
	if strings.TrimSpace(a.Description) == "" {
		return fmt.Errorf("action %s: a description is required", a.Name)
	}
	if err := checkText("action "+a.Name+" description", a.Description, MaxDescription); err != nil {
		return err
	}
	if err := checkParams(a.Params); err != nil {
		return fmt.Errorf("action %s: %v", a.Name, err)
	}
	if (len(a.Command) > 0) == (a.Prompt != "") {
		return fmt.Errorf("action %s: give either command (an argument list) or prompt, not both", a.Name)
	}
	if a.TimeoutSeconds < 0 || a.TimeoutSeconds > MaxTimeout {
		return fmt.Errorf("action %s: timeout_seconds is 0 to %d", a.Name, MaxTimeout)
	}
	names := map[string]bool{}
	for _, p := range a.Params {
		names[p.Name] = true
	}
	check := func(s string) error {
		for _, m := range placeholder.FindAllStringSubmatch(s, -1) {
			if !names[m[1]] {
				return fmt.Errorf("action %s: {%s} is not one of its params", a.Name, m[1])
			}
		}
		return nil
	}
	if len(a.Command) > 0 {
		if len(a.Command) > MaxCommand {
			return fmt.Errorf("action %s: a command has at most %d elements", a.Name, MaxCommand)
		}
		if strings.TrimSpace(a.Command[0]) == "" || placeholder.MatchString(a.Command[0]) {
			return fmt.Errorf("action %s: the program (command[0]) is fixed: no {params} in it", a.Name)
		}
		for _, el := range a.Command {
			if err := check(el); err != nil {
				return err
			}
		}
	} else {
		if err := checkText("action "+a.Name+" prompt", a.Prompt, MaxPrompt); err != nil {
			return err
		}
		if err := check(a.Prompt); err != nil {
			return err
		}
	}
	if !a.Confirm && Destructive(a.Name, a.Command) {
		return fmt.Errorf("action %s looks like a deploy, push or delete: mark it \"confirm\": true so a person approves each call", a.Name)
	}
	return nil
}

// Destructive reports whether an action's name or program deploys,
// pushes or deletes.
func Destructive(name string, command []string) bool {
	if destructive.MatchString(name) {
		return true
	}
	for i, el := range command {
		if i > 1 {
			break
		}
		if destructive.MatchString(el) {
			return true
		}
	}
	return false
}

// ValidatePublic checks what a session published (the server's side).
func ValidatePublic(as []Public) error {
	if len(as) > MaxActions {
		return fmt.Errorf("at most %d actions", MaxActions)
	}
	seen := map[string]bool{}
	for _, a := range as {
		if !nameRE.MatchString(a.Name) {
			return fmt.Errorf("action name %q: lower-case letters, digits and -, starting with a letter", a.Name)
		}
		if seen[a.Name] {
			return fmt.Errorf("action %q is listed twice", a.Name)
		}
		seen[a.Name] = true
		if err := checkText("action "+a.Name+" description", a.Description, MaxDescription); err != nil {
			return err
		}
		if a.Kind != KindCommand && a.Kind != KindPrompt {
			return fmt.Errorf("action %s: kind is command or prompt", a.Name)
		}
		switch a.Callers.Mode {
		case Owner, OwnerAgents, Handles:
		default:
			return fmt.Errorf("action %s: callers is owner, owner_agents or a list of handles", a.Name)
		}
		if err := checkParams(a.Params); err != nil {
			return fmt.Errorf("action %s: %v", a.Name, err)
		}
		if !a.Confirm && destructive.MatchString(a.Name) {
			return fmt.Errorf("action %s looks like a deploy, push or delete and must be marked confirm", a.Name)
		}
	}
	return nil
}

// plainValue refuses control characters (newlines included) and overlong
// values.
func plainValue(v string, max int, emptyOK bool) error {
	if !utf8.ValidString(v) {
		return errors.New("is not valid UTF-8")
	}
	if utf8.RuneCountInString(v) > max {
		return fmt.Errorf("is longer than %d characters", max)
	}
	if v == "" && !emptyOK {
		return errors.New("is empty")
	}
	for _, r := range v {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return errors.New("contains a control character or line break")
		}
	}
	return nil
}

func checkArg(p Param, v string) (string, error) {
	switch p.Type {
	case "bool":
		switch strings.ToLower(v) {
		case "true", "yes", "1", "on":
			return "true", nil
		case "false", "no", "0", "off":
			return "false", nil
		}
		return "", errors.New("is true or false")
	case "enum":
		if !slices.Contains(p.Enum, v) {
			return "", fmt.Errorf("is one of %s", strings.Join(p.Enum, ", "))
		}
		return v, nil
	}
	if err := plainValue(v, MaxArgLen, true); err != nil {
		return "", err
	}
	if strings.HasPrefix(v, "-") && !p.AllowDash {
		return "", errors.New("may not start with \"-\"")
	}
	if p.Pattern != "" {
		re, err := regexp.Compile(`^(?:` + p.Pattern + `)$`)
		if err != nil || !re.MatchString(v) {
			return "", fmt.Errorf("does not match %s", p.Pattern)
		}
	}
	return v, nil
}

// CheckArgs checks a call's arguments against params: no unknown names,
// every required one given, each value valid. It returns the arguments
// with defaults filled in.
func CheckArgs(params []Param, args map[string]string) (map[string]string, error) {
	out := map[string]string{}
	byName := map[string]Param{}
	for _, p := range params {
		byName[p.Name] = p
	}
	names := make([]string, 0, len(args))
	for k := range args {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		p, ok := byName[k]
		if !ok {
			if len(params) == 0 {
				return nil, fmt.Errorf("unknown argument %q: this action takes no arguments", k)
			}
			ns := make([]string, len(params))
			for i, p := range params {
				ns[i] = p.Name
			}
			return nil, fmt.Errorf("unknown argument %q (it takes %s)", k, strings.Join(ns, ", "))
		}
		v, err := checkArg(p, args[k])
		if err != nil {
			return nil, fmt.Errorf("argument %s %v", k, err)
		}
		out[k] = v
	}
	for _, p := range params {
		if _, ok := out[p.Name]; ok {
			continue
		}
		if p.Required {
			return nil, fmt.Errorf("argument %s is required", p.Name)
		}
		if p.Default != "" {
			v, _ := checkArg(p, p.Default)
			out[p.Name] = v
		} else if p.Type == "bool" {
			out[p.Name] = "false"
		}
	}
	return out, nil
}

// Caller is who calls an action.
type Caller struct {
	ID, Handle string
	// OwnerID is set when the caller is a hosted agent.
	OwnerID string
}

// Allowed reports whether caller may call an action of the session owned
// by ownerID. The owner (as a person) always may.
func Allowed(c Callers, caller Caller, ownerID string) bool {
	if caller.ID == "" || ownerID == "" {
		return false
	}
	if caller.ID == ownerID && caller.OwnerID == "" {
		return true
	}
	switch c.mode() {
	case OwnerAgents:
		return caller.OwnerID == ownerID
	case Handles:
		return slices.Contains(c.Handles, strings.ToLower(caller.Handle))
	}
	return false
}

func fill(s string, args map[string]string) string {
	return placeholder.ReplaceAllStringFunc(s, func(m string) string {
		return args[m[1:len(m)-1]]
	})
}

// Argv builds the argument vector of a command action: each {name} inside
// an element is replaced by its value, in place, so a value is always
// (part of) one argument. An element that is just "{name}" with an empty
// value is dropped. Nothing is ever run through a shell.
func Argv(cmd []string, args map[string]string) []string {
	out := make([]string, 0, len(cmd))
	for i, el := range cmd {
		if i > 0 {
			if m := placeholder.FindStringSubmatch(el); m != nil && m[0] == el && args[m[1]] == "" {
				continue
			}
			el = fill(el, args)
		}
		out = append(out, el)
	}
	return out
}

// RenderPrompt fills a prompt action's template.
func RenderPrompt(tmpl string, args map[string]string) string { return fill(tmpl, args) }

// MentionCall is "@handle/label action k=v ..." at the start of a message.
type MentionCall struct {
	Handle, Label, Action string
	Args                  map[string]string
}

var mentionCallRE = regexp.MustCompile(`^\s*@([A-Za-z0-9_][A-Za-z0-9_.-]*)/([A-Za-z0-9_][A-Za-z0-9_.-]*)[ \t]+([a-z][a-z0-9-]{0,39})(?:[ \t]+(.*))?$`)

// ParseMention reads an action call from a message's first line. ok is
// false when the message does not have that shape; err is set when it has
// it but its arguments are malformed.
func ParseMention(body string) (MentionCall, bool, error) {
	line, _, _ := strings.Cut(body, "\n")
	m := mentionCallRE.FindStringSubmatch(strings.TrimRight(line, " \t\r"))
	if m == nil {
		return MentionCall{}, false, nil
	}
	c := MentionCall{Handle: m[1], Label: m[2], Action: m[3], Args: map[string]string{}}
	rest := strings.TrimSpace(m[4])
	for rest != "" {
		k, v, ok := strings.Cut(rest, "=")
		if !ok || !paramRE.MatchString(k) {
			// Not k=v: it is a plain mention whose next word happens to be
			// an action's name ("@a/b run the tests please").
			return MentionCall{}, false, nil
		}
		rest = v
		if strings.HasPrefix(rest, `"`) {
			end := strings.Index(rest[1:], `"`)
			if end < 0 {
				return c, true, fmt.Errorf("argument %s: unterminated quote", k)
			}
			v, rest = rest[1:1+end], rest[2+end:]
			if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
				return c, true, fmt.Errorf("argument %s: expected a space after the closing quote", k)
			}
		} else {
			v, rest, _ = strings.Cut(rest, " ")
		}
		if _, dup := c.Args[k]; dup {
			return c, true, fmt.Errorf("argument %s is given twice", k)
		}
		c.Args[k] = v
		rest = strings.TrimLeft(rest, " \t")
	}
	return c, true, nil
}
