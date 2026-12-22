// Package idp runs Portiko's identity provider inside Agora (PORTIKO_EMBEDDED=1).
//
// The provider is served under BASE_URL/id, its issuer, on Agora's own port.
// Its tables live in their own PostgreSQL schema (portiko) of Agora's
// database, Agora registers itself as its client on every start, and Agora's
// relying party reaches it in-process (Loopback) rather than through the
// public URL, so startup never depends on the reverse proxy.
package idp

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Kolonnade/Portiko/provider"

	"github.com/Kolonnade/Agora/internal/config"
)

// Start migrates the provider's schema, starts the provider and registers
// Agora as its client. The caller closes it, and runs Sweep. A non-nil policy
// decides who may create an account, in place of PORTIKO_REGISTRATION.
func Start(ctx context.Context, c *config.Config, pool *pgxpool.Pool, log *slog.Logger, policy provider.RegistrationPolicy) (*provider.Provider, error) {
	e := c.Embedded
	if e == nil {
		return nil, fmt.Errorf("idp: PORTIKO_EMBEDDED is not set")
	}
	if e.OwnSchema {
		if _, err := pool.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS `+pgx.Identifier{config.PortikoSchema}.Sanitize()); err != nil {
			return nil, fmt.Errorf("idp: creating schema %s: %w", config.PortikoSchema, err)
		}
	}
	v, err := provider.Migrate(ctx, e.DatabaseURL)
	if err != nil {
		return nil, err
	}
	p, err := provider.New(ctx, ProviderConfig(c), provider.Options{
		RegistrationPolicy: policy,
		NoMail:             e.NoMail,
		OnSignInEvent: func(ctx context.Context, ev provider.SignInEvent) {
			log.Debug("sign-in", "stage", ev.Stage, "outcome", ev.Outcome, "reason", ev.Reason, "flow", ev.FlowID, "source", ev.Source)
		},
	})
	if err != nil {
		return nil, err
	}
	if err := p.RegisterClient(ctx, provider.Client{
		ID:                     c.ClientID,
		Secret:                 c.ClientSecret,
		Audience:               c.BaseURL,
		DisplayName:            "Agora",
		RedirectURIs:           []string{c.BaseURL + "/auth/callback"},
		PostLogoutRedirectURIs: []string{c.BaseURL + "/"},
		Scopes:                 []string{"openid", "profile", "email", "offline_access"},
		FirstParty:             true,
		BackchannelLogoutURI:   c.BaseURL + "/auth/backchannel-logout",
		EventsURI:              c.BaseURL + "/auth/events",
	}); err != nil {
		p.Close()
		return nil, err
	}
	log.Info("identity provider embedded", "issuer", c.Issuer, "schema_version", v,
		"registration", registrationMode(e, policy != nil), "passwords", e.Passwords, "smtp", e.SMTPHost != "")
	return p, nil
}

func registrationMode(e *config.Embedded, invite bool) string {
	switch {
	case invite:
		return "invite"
	case e.Registration != "":
		return e.Registration
	case e.BootstrapCode != "":
		return "code"
	default:
		return "open"
	}
}

// ProviderConfig is the provider's configuration, from Agora's.
func ProviderConfig(c *config.Config) *provider.Config {
	e := c.Embedded
	return &provider.Config{
		Issuer:            c.Issuer,
		DatabaseURL:       e.DatabaseURL,
		ServiceName:       e.ServiceName,
		WebAuthnRPID:      e.WebAuthnRPID,
		WebAuthnRPOrigins: e.WebAuthnOrigins,
		SMTPHost:          e.SMTPHost,
		SMTPPort:          e.SMTPPort,
		SMTPUsername:      e.SMTPUsername,
		SMTPPassword:      e.SMTPPassword,
		EmailFrom:         e.EmailFrom,
		TemplateDir:       e.TemplateDir,
		BootstrapCode:     e.BootstrapCode,
		Registration:      e.Registration,
		DevInsecure:       c.Insecure,
		CryptoKey:         e.CryptoKey,
		TrustedProxies:    e.TrustedProxies,
		TestMailDomains:   e.TestMailDomains,
		RateLimitExempt:   e.RateLimitExempt,
		MaxEmails:         e.MaxEmails,
		Passwords:         e.Passwords,
	}
}

// Loopback is an HTTP client that answers requests for the issuer's origin
// from h in-process, and sends anything else out as usual. Agora's relying
// party uses it for discovery, keys, tokens and end-session, so it never
// depends on the public URL resolving back to this process.
func Loopback(issuer string, h http.Handler) *http.Client {
	u, _ := url.Parse(issuer)
	return &http.Client{Timeout: 10 * time.Second, Transport: &loopback{host: u.Host, scheme: u.Scheme, h: h}}
}

type loopback struct {
	host, scheme string
	h            http.Handler
}

func (l *loopback) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != l.host || req.URL.Scheme != l.scheme {
		return http.DefaultTransport.RoundTrip(req)
	}
	in := req.Clone(req.Context())
	in.RemoteAddr = "127.0.0.1:0"
	in.RequestURI = req.URL.RequestURI()
	in.Host = l.host
	if in.Body == nil {
		in.Body = http.NoBody
	}
	rec := httptest.NewRecorder()
	l.h.ServeHTTP(rec, in)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}
