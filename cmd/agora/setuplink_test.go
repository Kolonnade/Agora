package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

func TestMain(m *testing.M) { tu.Main(m) }

func TestParseEnv(t *testing.T) {
	got := parseEnv("# note\n\nBASE_URL=https://a.example\nexport PORT=8090\nDATABASE_URL=\"postgres://agora@/agora?host=/run/postgresql\"\nX='a b'\n#Y=1\nEMPTY=\nK=a=b\nbroken\n")
	want := map[string]string{"BASE_URL": "https://a.example", "PORT": "8090", "DATABASE_URL": "postgres://agora@/agora?host=/run/postgresql", "X": "a b", "EMPTY": "", "K": "a=b"}
	if len(got) != len(want) {
		t.Errorf("got %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

func TestSetupLinkCommand(t *testing.T) {
	pool := tu.Pool(t)
	key := strings.Repeat("ab", 32)
	set := map[string]string{"BASE_URL": "https://agora.example.com", "DATABASE_URL": pool.Config().ConnString(), "COOKIE_KEY": key, "SESSION_KEY": key,
		"STORAGE_DIR": t.TempDir(), "PORTIKO_EMBEDDED": "1", "PORTIKO_CRYPTO_KEY": key}
	var file strings.Builder
	for k, v := range set {
		file.WriteString(k + "=" + v + "\n")
		t.Setenv(k, "") // restored after the test
	}
	for _, k := range []string{"INSECURE", "PORTIKO_SMTP_HOST", "PORTIKO_EMAIL_FROM", "PORTIKO_NO_MAIL", "PORTIKO_ISSUER", "SIGNUP"} {
		t.Setenv(k, "")
	}
	path := filepath.Join(t.TempDir(), "agora.env")
	if err := os.WriteFile(path, []byte(file.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := setupLink([]string{"-env", path}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "https://agora.example.com/setup/") {
		t.Fatalf("no link: %s", &out)
	}
	if err := setupLink([]string{"-env", path, "-recover", "@ada"}, &out); err == nil || !strings.Contains(err.Error(), "no active member") {
		t.Errorf("recovering nobody: %v", err)
	}
	if _, err := store.New(pool).UpsertMember(context.Background(), "sub", "ada@example.com", "Ada", ""); err != nil {
		t.Fatal(err)
	}
	if err := setupLink([]string{"-env", path}, &out); err == nil || !strings.Contains(err.Error(), "already has an account") {
		t.Errorf("a second first account: %v", err)
	}
	out.Reset()
	if err := setupLink([]string{"-env", path, "-recover", "@ada"}, &out); err != nil || !strings.Contains(out.String(), "sign in as @ada") {
		t.Errorf("recovery: %v %s", err, &out)
	}
	t.Setenv("PORTIKO_SMTP_HOST", "smtp.example.com")
	t.Setenv("PORTIKO_EMAIL_FROM", "a@example.com")
	if err := setupLink([]string{"-env", path}, &out); err == nil || !strings.Contains(err.Error(), "sends no email") {
		t.Errorf("with email on: %v", err)
	}
	if err := setupLink([]string{"-env", path + ".missing"}, &out); err == nil {
		t.Error("a missing settings file was accepted")
	}
}
