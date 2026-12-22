package config

import (
	"os"
	"strconv"
	"strings"
)

// Invites is who may join this Agora (docs/invites.md).
type Invites struct {
	// Signup is "invite" (only addresses approved through an invite link may
	// create an account) or "open" (PORTIKO_REGISTRATION decides). It applies
	// to the embedded provider only; with an external issuer, the issuer's
	// own registration setting decides, and Signup is empty.
	Signup string // SIGNUP (default invite when embedded)
	// AdminEmails may always create an account, invite or not, and their
	// being set turns off the empty-instance rule (the first account on an
	// Agora with no members needs no invite).
	AdminEmails []string // ADMIN_EMAILS, comma-separated
	// MembersCanInvite lets every member create sign-up invites; the admin
	// always may.
	MembersCanInvite bool // MEMBERS_CAN_INVITE (default true)
	// PerMember is how many usable invites a member other than the admin
	// may hold at once.
	PerMember int // INVITES_PER_MEMBER (default 5)
}

// InviteOnly reports whether new accounts need an invite.
func (c *Config) InviteOnly() bool { return c.Invites.Signup == "invite" }

// NoMail reports whether this Agora signs people up without email.
func (c *Config) NoMail() bool { return c.Embedded != nil && c.Embedded.NoMail }

func loadInvites(c *Config) []string {
	var errs []string
	i := &c.Invites
	i.Signup = strings.ToLower(strings.TrimSpace(os.Getenv("SIGNUP")))
	switch {
	case c.Embedded == nil && i.Signup != "":
		errs = append(errs, "SIGNUP applies only with PORTIKO_EMBEDDED=1; with an external issuer its own registration setting decides")
	case c.Embedded == nil:
	case i.Signup == "":
		i.Signup = "invite"
	case i.Signup != "invite" && i.Signup != "open":
		errs = append(errs, "SIGNUP must be invite or open")
	case i.Signup == "open" && c.NoMail():
		errs = append(errs, "SIGNUP=open needs email (PORTIKO_SMTP_HOST); without it people join by invite link")
	}
	for _, e := range strings.Split(os.Getenv("ADMIN_EMAILS"), ",") {
		if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
			if !strings.Contains(e, "@") {
				errs = append(errs, "ADMIN_EMAILS: "+e+" is not an email address")
				continue
			}
			// Left over from an example: nobody could create the first account.
			if _, d, _ := strings.Cut(e, "@"); !c.Insecure && c.Embedded != nil && !c.NoMail() && (d == "example.com" || d == "example.net" || d == "example.org") {
				errs = append(errs, "ADMIN_EMAILS is still the example "+e+": put your own email address there. Only the addresses in it can create the first account")
				continue
			}
			i.AdminEmails = append(i.AdminEmails, e)
		}
	}
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv("MEMBERS_CAN_INVITE"))); v {
	case "", "1", "true", "yes", "on":
		i.MembersCanInvite = true
	case "0", "false", "no", "off":
	default:
		errs = append(errs, "MEMBERS_CAN_INVITE must be true or false")
	}
	i.PerMember = 5
	if v := strings.TrimSpace(os.Getenv("INVITES_PER_MEMBER")); v != "" {
		if n, err := strconv.Atoi(v); err != nil || n < 0 || n > 1000 {
			errs = append(errs, "INVITES_PER_MEMBER must be an integer from 0 to 1000")
		} else {
			i.PerMember = n
		}
	}
	return errs
}
