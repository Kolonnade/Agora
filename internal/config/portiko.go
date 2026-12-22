package config

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// IssuerPath is where the embedded identity provider is served: its issuer
// is BASE_URL + IssuerPath.
const IssuerPath = "/id"

// PortikoSchema is the PostgreSQL schema the embedded provider's tables live
// in when PORTIKO_DATABASE_URL is not set.
const PortikoSchema = "portiko"

// Embedded is the identity provider Agora runs in-process when
// PORTIKO_EMBEDDED=1. Each field is read from the PORTIKO_* variable named
// beside it; docs/configuration.md describes them.
type Embedded struct {
	DatabaseURL string // PORTIKO_DATABASE_URL (default: DATABASE_URL with search_path=portiko)
	// OwnSchema is true when DatabaseURL is the default, so Agora creates the
	// portiko schema in its own database before migrating.
	OwnSchema bool

	CryptoKey     [32]byte // PORTIKO_CRYPTO_KEY, hex, exactly 32 bytes
	ServiceName   string   // PORTIKO_SERVICE_NAME (default "Agora")
	Registration  string   // PORTIKO_REGISTRATION: open, code or closed (default: Portiko's)
	BootstrapCode string   // PORTIKO_BOOTSTRAP_CODE, the invitation code for REGISTRATION=code
	Passwords     string   // PORTIKO_PASSWORDS: allow or off (default allow)
	MaxEmails     int      // PORTIKO_MAX_EMAILS (default: Portiko's, 3)
	TemplateDir   string   // PORTIKO_TEMPLATE_DIR, optional page and mail overrides

	EmailFrom    string // PORTIKO_EMAIL_FROM, e.g. "Agora <agora@sstools.co>"
	SMTPHost     string // PORTIKO_SMTP_HOST, e.g. email-smtp.us-east-1.amazonaws.com
	SMTPPort     int    // PORTIKO_SMTP_PORT (default 587, STARTTLS)
	SMTPUsername string // PORTIKO_SMTP_USERNAME (the SES SMTP user name)
	SMTPPassword string // PORTIKO_SMTP_PASSWORD (the SES SMTP password)

	// NoMail: this Agora sends no email. People get in through links, never
	// emailed codes (docs/invites.md). It is so when PORTIKO_SMTP_HOST is
	// empty, except in development, where codes go to the log unless
	// PORTIKO_NO_MAIL=1.
	NoMail bool

	TrustedProxies  []netip.Prefix // PORTIKO_TRUSTED_PROXIES (default 127.0.0.1,::1)
	RateLimitExempt []netip.Prefix // PORTIKO_RATE_LIMIT_EXEMPT, test machines only
	TestMailDomains []string       // PORTIKO_TEST_MAIL_DOMAINS, reserved test domains only

	// WebAuthnRPID and WebAuthnOrigins come from BASE_URL: its host name, and
	// the origin itself.
	WebAuthnRPID    string
	WebAuthnOrigins []string
}

// loadPortiko settles how Agora signs people in. With PORTIKO_EMBEDDED=1 it
// runs its own provider at BASE_URL/id and is that provider's client;
// otherwise PORTIKO_ISSUER names an external one. It runs after the keys are
// read, because the embedded client secret is derived from COOKIE_KEY.
func loadPortiko(c *Config) []string {
	var errs []string
	switch v := os.Getenv("PORTIKO_EMBEDDED"); v {
	case "", "0":
		if c.Issuer == "" {
			errs = append(errs, "PORTIKO_ISSUER is required (or PORTIKO_EMBEDDED=1 to run the identity provider in Agora)")
		}
		if c.ClientID == "" {
			errs = append(errs, "PORTIKO_CLIENT_ID is required")
		}
		return errs
	case "1":
	default:
		return []string{"PORTIKO_EMBEDDED must be 1 or 0"}
	}

	issuer := c.BaseURL + IssuerPath
	if c.Issuer != "" && strings.TrimSuffix(c.Issuer, "/") != issuer {
		errs = append(errs, "PORTIKO_ISSUER must be unset with PORTIKO_EMBEDDED=1 (the issuer is BASE_URL/id)")
	}
	c.Issuer = issuer
	if c.ClientID == "" {
		c.ClientID = "agora"
	}
	if c.ClientSecret != "" {
		errs = append(errs, "PORTIKO_CLIENT_SECRET must be unset with PORTIKO_EMBEDDED=1 (Agora derives it)")
	}
	if len(c.CookieKey) > 0 {
		c.ClientSecret = deriveSecret(c.CookieKey, "agora/portiko-client-secret")
	}

	e := &Embedded{
		DatabaseURL:   os.Getenv("PORTIKO_DATABASE_URL"),
		ServiceName:   env("PORTIKO_SERVICE_NAME", "Agora"),
		Registration:  os.Getenv("PORTIKO_REGISTRATION"),
		BootstrapCode: os.Getenv("PORTIKO_BOOTSTRAP_CODE"),
		Passwords:     strings.ToLower(env("PORTIKO_PASSWORDS", "allow")),
		TemplateDir:   os.Getenv("PORTIKO_TEMPLATE_DIR"),
		EmailFrom:     os.Getenv("PORTIKO_EMAIL_FROM"),
		SMTPHost:      os.Getenv("PORTIKO_SMTP_HOST"),
		SMTPUsername:  os.Getenv("PORTIKO_SMTP_USERNAME"),
		SMTPPassword:  os.Getenv("PORTIKO_SMTP_PASSWORD"),
	}
	c.Embedded = e
	if e.DatabaseURL == "" && c.DatabaseURL != "" {
		e.DatabaseURL, e.OwnSchema = WithSearchPath(c.DatabaseURL, PortikoSchema), true
	}
	if u, err := url.Parse(c.BaseURL); err == nil && u.Hostname() != "" {
		e.WebAuthnRPID = u.Hostname()
		e.WebAuthnOrigins = []string{c.BaseURL}
	}

	if v := os.Getenv("PORTIKO_CRYPTO_KEY"); v == "" {
		errs = append(errs, "PORTIKO_CRYPTO_KEY is required with PORTIKO_EMBEDDED=1 (generate with: openssl rand -hex 32)")
	} else if b, err := hex.DecodeString(strings.TrimSpace(v)); err != nil || len(b) != 32 {
		errs = append(errs, "PORTIKO_CRYPTO_KEY must be 32 bytes of hex (openssl rand -hex 32)")
	} else {
		copy(e.CryptoKey[:], b)
	}

	// The same rules as the portiko command (Portiko docs/registration.md):
	// provider.New skips them for a Config built by hand.
	if e.BootstrapCode != "" && len(e.BootstrapCode) < 16 {
		errs = append(errs, "PORTIKO_BOOTSTRAP_CODE must be at least 16 characters (openssl rand -hex 16)")
	}
	switch e.Registration {
	case "", "closed":
	case "code":
		if e.BootstrapCode == "" {
			errs = append(errs, "PORTIKO_REGISTRATION=code needs PORTIKO_BOOTSTRAP_CODE")
		}
	case "open":
		if e.BootstrapCode != "" {
			errs = append(errs, "PORTIKO_REGISTRATION=open ignores PORTIKO_BOOTSTRAP_CODE; unset one of them")
		}
	default:
		errs = append(errs, "PORTIKO_REGISTRATION must be open, code or closed")
	}
	if e.Passwords != "allow" && e.Passwords != "off" {
		errs = append(errs, "PORTIKO_PASSWORDS must be allow or off")
	}

	e.SMTPPort = 587
	if v := os.Getenv("PORTIKO_SMTP_PORT"); v != "" {
		if n, err := strconv.Atoi(v); err != nil || n <= 0 || n > 65535 {
			errs = append(errs, "PORTIKO_SMTP_PORT must be a port number")
		} else {
			e.SMTPPort = n
		}
	}
	if e.SMTPHost != "" && e.EmailFrom == "" {
		errs = append(errs, "PORTIKO_SMTP_HOST needs PORTIKO_EMAIL_FROM")
	}
	// Without SMTP the provider would print sign-in codes to the log, which is
	// a development convenience and an account takeover in production.
	e.NoMail = e.SMTPHost == "" && !c.Insecure
	switch v := os.Getenv("PORTIKO_NO_MAIL"); v {
	case "", "0":
	case "1":
		if e.SMTPHost != "" {
			errs = append(errs, "PORTIKO_NO_MAIL=1 and PORTIKO_SMTP_HOST contradict each other; unset one of them")
		}
		e.NoMail = true
	default:
		errs = append(errs, "PORTIKO_NO_MAIL must be 1 or 0")
	}
	if e.NoMail && e.SMTPHost == "" && (e.EmailFrom != "" || e.SMTPUsername != "" || e.SMTPPassword != "") {
		// Half a mail configuration is a mistake, not a choice.
		errs = append(errs, "PORTIKO_SMTP_HOST is missing, but other email settings are set; set it, or unset PORTIKO_EMAIL_FROM, PORTIKO_SMTP_USERNAME and PORTIKO_SMTP_PASSWORD to run without email")
	}
	if v := os.Getenv("PORTIKO_MAX_EMAILS"); v != "" {
		if n, err := strconv.Atoi(v); err != nil || n < 1 || n > 10 {
			errs = append(errs, "PORTIKO_MAX_EMAILS must be an integer from 1 to 10")
		} else {
			e.MaxEmails = n
		}
	}

	var perr []string
	e.TrustedProxies, perr = prefixes("PORTIKO_TRUSTED_PROXIES", env("PORTIKO_TRUSTED_PROXIES", "127.0.0.1,::1"))
	errs = append(errs, perr...)
	e.RateLimitExempt, perr = prefixes("PORTIKO_RATE_LIMIT_EXEMPT", os.Getenv("PORTIKO_RATE_LIMIT_EXEMPT"))
	errs = append(errs, perr...)
	for _, d := range strings.Split(os.Getenv("PORTIKO_TEST_MAIL_DOMAINS"), ",") {
		if d = strings.ToLower(strings.TrimSpace(d)); d != "" {
			e.TestMailDomains = append(e.TestMailDomains, d)
		}
	}
	// The provider refuses unreserved test domains and over-broad exemptions
	// itself, at startup; production should set neither.
	if !c.Insecure && (len(e.TestMailDomains) > 0 || len(e.RateLimitExempt) > 0) {
		errs = append(errs, "PORTIKO_TEST_MAIL_DOMAINS and PORTIKO_RATE_LIMIT_EXEMPT are for development (INSECURE=1) only")
	}
	return errs
}

// deriveSecret is a stable secret bound to key and label.
func deriveSecret(key []byte, label string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(label))
	return hex.EncodeToString(m.Sum(nil))
}

// WithSearchPath returns the connection string dsn with its search_path set to
// schema. It understands both the URL and the keyword/value forms.
func WithSearchPath(dsn, schema string) string {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		if u, err := url.Parse(dsn); err == nil {
			q := u.Query()
			q.Set("search_path", schema)
			u.RawQuery = q.Encode()
			return u.String()
		}
	}
	return strings.TrimSpace(dsn) + " search_path=" + schema
}

// prefixes parses a comma-separated list of addresses and CIDRs.
func prefixes(name, list string) ([]netip.Prefix, []string) {
	var out []netip.Prefix
	var errs []string
	for _, p := range strings.Split(list, ",") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		var pr netip.Prefix
		var err error
		if strings.Contains(p, "/") {
			pr, err = netip.ParsePrefix(p)
		} else {
			var a netip.Addr
			if a, err = netip.ParseAddr(p); err == nil {
				pr = netip.PrefixFrom(a, a.BitLen())
			}
		}
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %q is not an IP address or CIDR", name, p))
			continue
		}
		out = append(out, pr.Masked())
	}
	return out, errs
}
