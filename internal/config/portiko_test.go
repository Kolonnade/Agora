package config

import (
	"strings"
	"testing"
)

const testKey = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"

func baseEnv(t *testing.T, extra map[string]string) {
	env := map[string]string{
		"BASE_URL": "https://agora.example.com", "DATABASE_URL": "postgres://agora@/agora?host=/run/postgresql&sslmode=disable",
		"COOKIE_KEY": testKey, "SESSION_KEY": testKey, "INSECURE": "",
		"PORTIKO_ISSUER": "", "PORTIKO_CLIENT_ID": "", "PORTIKO_CLIENT_SECRET": "", "PORTIKO_EMBEDDED": "",
		"PORTIKO_CRYPTO_KEY": "", "PORTIKO_DATABASE_URL": "", "PORTIKO_REGISTRATION": "", "PORTIKO_BOOTSTRAP_CODE": "",
		"PORTIKO_PASSWORDS": "", "PORTIKO_SMTP_HOST": "", "PORTIKO_SMTP_PORT": "", "PORTIKO_EMAIL_FROM": "",
		"PORTIKO_NO_MAIL": "", "PORTIKO_SMTP_USERNAME": "", "PORTIKO_SMTP_PASSWORD": "",
		"PORTIKO_TEST_MAIL_DOMAINS": "", "PORTIKO_RATE_LIMIT_EXEMPT": "", "PORTIKO_TRUSTED_PROXIES": "",
		"SIGNUP": "", "ADMIN_EMAILS": "", "MEMBERS_CAN_INVITE": "", "INVITES_PER_MEMBER": "",
	}
	for k, v := range extra {
		env[k] = v
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
}

func TestEmbeddedConfig(t *testing.T) {
	baseEnv(t, map[string]string{
		"PORTIKO_EMBEDDED": "1", "PORTIKO_CRYPTO_KEY": testKey, "PORTIKO_REGISTRATION": "open",
		"PORTIKO_SMTP_HOST": "email-smtp.us-east-1.amazonaws.com", "PORTIKO_EMAIL_FROM": "Agora <agora@example.com>",
	})
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	e := c.Embedded
	if c.Issuer != "https://agora.example.com/id" || c.ClientID != "agora" || len(c.ClientSecret) != 64 {
		t.Fatalf("issuer %q client %q secret %d", c.Issuer, c.ClientID, len(c.ClientSecret))
	}
	if e.WebAuthnRPID != "agora.example.com" || e.WebAuthnOrigins[0] != "https://agora.example.com" {
		t.Fatalf("webauthn %q %v", e.WebAuthnRPID, e.WebAuthnOrigins)
	}
	if !e.OwnSchema || !strings.Contains(e.DatabaseURL, "search_path=portiko") || !strings.Contains(e.DatabaseURL, "host=%2Frun%2Fpostgresql") {
		t.Fatalf("database %q own %v", e.DatabaseURL, e.OwnSchema)
	}
	if !c.InviteOnly() || !c.Invites.MembersCanInvite || c.Invites.PerMember != 5 {
		t.Fatalf("invites %+v", c.Invites)
	}
	if e.Passwords != "allow" || e.SMTPPort != 587 || len(e.TrustedProxies) != 2 {
		t.Fatalf("passwords %q port %d proxies %v", e.Passwords, e.SMTPPort, e.TrustedProxies)
	}
	again, _ := Load()
	if again.ClientSecret != c.ClientSecret {
		t.Fatal("the derived client secret is not stable")
	}
}

func TestEmbeddedConfigRefusals(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{}, "PORTIKO_ISSUER is required"},
		{map[string]string{"PORTIKO_EMBEDDED": "1"}, "PORTIKO_CRYPTO_KEY is required"},
		{map[string]string{"PORTIKO_EMBEDDED": "1", "PORTIKO_CRYPTO_KEY": testKey, "PORTIKO_EMAIL_FROM": "a@example.com"}, "PORTIKO_SMTP_HOST is missing"},
		{map[string]string{"PORTIKO_EMBEDDED": "1", "PORTIKO_CRYPTO_KEY": testKey, "SIGNUP": "open"}, "SIGNUP=open needs email"},
		{map[string]string{"PORTIKO_EMBEDDED": "1", "PORTIKO_NO_MAIL": "1", "PORTIKO_SMTP_HOST": "smtp.example.com"}, "contradict each other"},
		{map[string]string{"PORTIKO_EMBEDDED": "1", "PORTIKO_ISSUER": "https://accounts.example.com"}, "PORTIKO_ISSUER must be unset"},
		{map[string]string{"PORTIKO_EMBEDDED": "1", "PORTIKO_REGISTRATION": "code"}, "needs PORTIKO_BOOTSTRAP_CODE"},
		{map[string]string{"PORTIKO_EMBEDDED": "1", "PORTIKO_REGISTRATION": "invite"}, "must be open, code or closed"},
		{map[string]string{"PORTIKO_EMBEDDED": "1", "PORTIKO_TEST_MAIL_DOMAINS": "example.test"}, "development (INSECURE=1) only"},
		{map[string]string{"PORTIKO_EMBEDDED": "1", "PORTIKO_TRUSTED_PROXIES": "nope"}, "not an IP address"},
		{map[string]string{"PORTIKO_ISSUER": "https://accounts.example.com", "PORTIKO_CLIENT_ID": "agora", "SIGNUP": "invite"}, "SIGNUP applies only with PORTIKO_EMBEDDED=1"},
		{map[string]string{"PORTIKO_EMBEDDED": "1", "SIGNUP": "maybe"}, "SIGNUP must be invite or open"},
		{map[string]string{"PORTIKO_EMBEDDED": "1", "ADMIN_EMAILS": "nobody"}, "is not an email address"},
		{map[string]string{"PORTIKO_EMBEDDED": "1", "PORTIKO_SMTP_HOST": "smtp.example.com", "ADMIN_EMAILS": "you@example.com"}, "ADMIN_EMAILS is still the example"},
		{map[string]string{"PORTIKO_EMBEDDED": "1", "INVITES_PER_MEMBER": "-1"}, "INVITES_PER_MEMBER must be"},
	} {
		baseEnv(t, tc.env)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: got %v, want %q", tc.env, err, tc.want)
		}
	}
}

func TestNoMailConfig(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		want bool
	}{
		{map[string]string{}, true},
		{map[string]string{"PORTIKO_SMTP_HOST": "smtp.example.com", "PORTIKO_EMAIL_FROM": "a@example.com"}, false},
		{map[string]string{"INSECURE": "1"}, false},
		{map[string]string{"INSECURE": "1", "PORTIKO_NO_MAIL": "1"}, true},
	} {
		tc.env["PORTIKO_EMBEDDED"], tc.env["PORTIKO_CRYPTO_KEY"] = "1", testKey
		baseEnv(t, tc.env)
		c, err := Load()
		if err != nil {
			t.Fatalf("%v: %v", tc.env, err)
		}
		if c.NoMail() != tc.want {
			t.Errorf("%v: NoMail = %v", tc.env, c.NoMail())
		}
	}
}

func TestWithSearchPath(t *testing.T) {
	if got := WithSearchPath("postgres:///agora_dev?host=/tmp", "portiko"); got != "postgres:///agora_dev?host=%2Ftmp&search_path=portiko" {
		t.Errorf("url form: %q", got)
	}
	if got := WithSearchPath("host=/tmp dbname=agora", "portiko"); got != "host=/tmp dbname=agora search_path=portiko" {
		t.Errorf("keyword form: %q", got)
	}
}
