package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/config"
	"github.com/Kolonnade/Agora/internal/db"
	"github.com/Kolonnade/Agora/internal/keys"
	"github.com/Kolonnade/Agora/internal/store"
)

const setupLinkTTL = time.Hour

// serviceUser runs Agora on Linux (deploy/agora.service). PostgreSQL knows it
// by that name, so root becomes it before connecting.
const serviceUser = "agora"

// setupLink prints a one-time link for an Agora that sends no email
// (docs/invites.md): for the first account, or with -recover for a member who
// can't sign in. Being able to read the server's settings is what allows it.
func setupLink(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("setup-link", flag.ContinueOnError)
	who := fs.String("recover", "", "make a link that lets this member back in (@handle or email address)")
	envFile := fs.String("env", "", "the server's settings file (default: the environment, then /etc/agora/agora.env or ~/agora-server/agora.env)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("setup-link: unexpected %q", fs.Arg(0))
	}
	if *envFile != "" || os.Getenv("DATABASE_URL") == "" {
		if err := loadServerEnv(*envFile); err != nil {
			return err
		}
	}
	if os.Geteuid() == 0 {
		if u, err := user.Lookup(serviceUser); err == nil {
			return runAs(u, *who, out)
		}
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if !cfg.NoMail() {
		return errors.New("setup-link is for an Agora that sends no email. This one signs people up with emailed codes, or uses another sign-in service: open " + cfg.BaseURL + " and create your account there")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	return makeSetupLink(ctx, store.New(pool), cfg.BaseURL, *who, out)
}

func makeSetupLink(ctx context.Context, st *store.Store, base, who string, out io.Writer) error {
	var m store.Member
	if who != "" {
		var err error
		if m, err = st.MemberByHandleOrEmail(ctx, who); errors.Is(err, store.ErrNotFound) || (err == nil && m.Subject == "") {
			return fmt.Errorf("no active member %q", who)
		} else if err != nil {
			return setupErr(err)
		}
	}
	secret, _, _, err := keys.New()
	if err != nil {
		return err
	}
	code := strings.TrimPrefix(secret, keys.Prefix)
	if err := st.CreateSetupLink(ctx, m.ID, api.SetupHash(code), setupLinkTTL); errors.Is(err, store.ErrHasMembers) {
		return errors.New("this Agora already has an account. A member can invite you (Settings, Invites). To let someone back in, use: agora setup-link -recover @handle")
	} else if err != nil {
		return setupErr(err)
	}
	link := strings.TrimSuffix(base, "/") + "/setup/" + code
	if who == "" {
		_, err = fmt.Fprintf(out, "Open this link within an hour to create the first account, the admin:\n\n  %s\n\nAnyone with the link can use it, so keep it to yourself.\n", link)
	} else {
		_, err = fmt.Fprintf(out, "Send this link to %s (@%s). Within an hour, it lets them add a new passkey or password:\n\n  %s\n\nAnyone with the link can sign in as @%s, so send it privately.\n", m.Name, m.Handle, link, m.Handle)
	}
	return err
}

// setupErr explains a database the server has not prepared yet.
func setupErr(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "42P01" { // undefined_table
		return errors.New("the database is not ready: start this version of Agora first, then run this again")
	}
	return err
}

// loadServerEnv puts the settings file's variables in the environment.
func loadServerEnv(path string) error {
	_, content, err := readServerEnv(path)
	if err != nil {
		return err
	}
	for k, v := range parseEnv(content) {
		if err := os.Setenv(k, v); err != nil {
			return err
		}
	}
	return nil
}

// readServerEnv finds and reads the settings file: path, or where the
// self-hosting guide puts it.
func readServerEnv(path string) (string, string, error) {
	paths := []string{path}
	if path == "" {
		paths = []string{"/etc/agora/agora.env"}
		if home, err := os.UserHomeDir(); err == nil {
			paths = append(paths, filepath.Join(home, "agora-server", "agora.env"))
		}
	}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		switch {
		case errors.Is(err, os.ErrNotExist) && path == "":
			continue
		case errors.Is(err, os.ErrPermission):
			return "", "", fmt.Errorf("can't read %s: run this with sudo", p)
		case err != nil:
			return "", "", err
		}
		return p, string(b), nil
	}
	return "", "", errors.New("no settings found: run this with sudo on the computer that runs Agora, or name its settings file with -env")
}

// parseEnv reads KEY=VALUE lines as systemd's EnvironmentFile and a shell both
// do for simple values: comments, blank lines, one pair of quotes.
func parseEnv(s string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimPrefix(strings.TrimSpace(line), "export ")
		k, v, ok := strings.Cut(line, "=")
		if k = strings.TrimSpace(k); !ok || k == "" || strings.HasPrefix(k, "#") {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		out[k] = v
	}
	return out
}

// runAs runs this command again as u, with the settings already in the
// environment.
func runAs(u *user.User, who string, out io.Writer) error {
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return err
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	args := []string{"setup-link"}
	if who != "" {
		args = append(args, "-recover="+who)
	}
	c := exec.Command(exe, args...)
	c.Dir, c.Stdout, c.Stderr = "/", out, os.Stderr
	c.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
	err = c.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		os.Exit(exit.ExitCode()) // it has said why
	}
	return err
}

// keepOwner gives f the owner of the file it replaces.
func keepOwner(f *os.File, fi os.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || (int(st.Uid) == os.Geteuid() && int(st.Gid) == os.Getegid()) {
		return nil
	}
	return f.Chown(int(st.Uid), int(st.Gid))
}
