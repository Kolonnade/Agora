package server

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Kolonnade/Portiko/provider"
	"github.com/Kolonnade/Portiko/rp/session"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
)

// NeedInvite is what someone without an invite is told (docs/invites.md).
const NeedInvite = "Ask a member of this Agora for an invite link."

// NeedAdmin is what someone is told while there is nobody to ask (0206).
const NeedAdmin = "This Agora has no accounts yet, and this address can’t create the first one. If you run it, check ADMIN_EMAILS in its settings."

// waitingForAdmin reports whether nobody has an account yet and ADMIN_EMAILS
// says who may create the first.
func (s *Server) waitingForAdmin(ctx context.Context) (bool, error) {
	if s.Cfg.NoMail() || len(s.Cfg.Invites.AdminEmails) == 0 {
		return false, nil
	}
	has, err := s.Store.HasMembers(ctx)
	return !has, err
}

// setupCommand is agora setup-link as it has to be typed for the program that
// was started as arg0 (0208): with its path, because it is rarely on the PATH,
// and with sudo on Linux, where only root can read the settings. A home folder
// becomes ~, so the front page doesn't show whose it is.
func setupCommand(arg0, home, goos string) string {
	if !filepath.IsAbs(arg0) || filepath.Base(arg0) != "agora" {
		return "agora setup-link"
	}
	if home != "" && strings.HasPrefix(arg0, home+"/") {
		return "~" + strings.TrimPrefix(arg0, home) + " setup-link"
	}
	if goos == "linux" {
		return "sudo " + arg0 + " setup-link"
	}
	return arg0 + " setup-link"
}

func (s *Server) inviteSettings() api.InviteSettings {
	return api.InviteSettings{MembersCanInvite: s.Cfg.Invites.MembersCanInvite, PerMember: s.Cfg.Invites.PerMember}
}

// registrationPolicy is the embedded provider's RegistrationPolicy when
// sign-up is invite-only, else nil (PORTIKO_REGISTRATION decides).
func (s *Server) registrationPolicy() provider.RegistrationPolicy {
	if !s.Cfg.InviteOnly() {
		return nil
	}
	return func(ctx context.Context, email string) (bool, string, error) {
		ok, err := s.admitWithoutInvite(ctx, email)
		if err != nil || ok {
			return ok, "", err
		}
		if ok, err = s.Store.SignupApproved(ctx, email); err != nil || ok {
			return ok, "", err
		}
		if waiting, err := s.waitingForAdmin(ctx); err != nil {
			return false, "", err
		} else if waiting {
			s.Log.Warn("sign-up refused: only an address in ADMIN_EMAILS can create the first account; if that was you, correct the setting and restart")
			return false, NeedAdmin, nil
		}
		s.Log.Info("sign-up refused: no invite")
		return false, NeedInvite, nil
	}
}

// admitWithoutInvite is the way in for the people who run the instance: an
// address in ADMIN_EMAILS, or, when ADMIN_EMAILS is empty, anyone while the
// instance has no members yet (so the first account, the admin, can exist).
// An Agora that sends no email has neither: its first account needs the link
// from agora setup-link.
func (s *Server) admitWithoutInvite(ctx context.Context, email string) (bool, error) {
	if s.Cfg.NoMail() {
		return false, nil // no code would prove the address; a link is needed
	}
	admins := s.Cfg.Invites.AdminEmails
	if len(admins) > 0 {
		return slices.Contains(admins, store.NormalizeEmail(email)), nil
	}
	has, err := s.Store.HasMembers(ctx)
	return !has, err
}

// onSignIn records the person signing in. A new member uses their newest
// invite approval, which counts a use of the invite and adds them to its
// room. When sign-up is invite-only a new member needs one (or the way in
// admitWithoutInvite allows), even if the provider already holds their
// account, so an account made while sign-up was open does not get in.
func (s *Server) onSignIn(ctx context.Context, sess *session.Session) error {
	_, err := s.Store.MemberBySubject(ctx, sess.Subject)
	isNew := errors.Is(err, store.ErrNotFound)
	if err != nil && !isNew {
		return err
	}
	var approval *store.Approval
	if isNew {
		a, err := s.Store.ClaimApproval(ctx, sess.Email)
		switch {
		case err == nil:
			approval = &a
		case !errors.Is(err, store.ErrNotFound):
			return err
		case s.Cfg.InviteOnly():
			ok, err := s.admitWithoutInvite(ctx, sess.Email)
			if err != nil {
				return err
			}
			if !ok {
				s.Log.Info("sign-in refused: new member with no invite")
				return errors.New(NeedInvite)
			}
		}
	}
	m, err := s.Store.UpsertMember(ctx, sess.Subject, sess.Email, sess.Name, sess.Avatar)
	if err != nil {
		return err
	}
	if m.Status != "active" {
		return errors.New("this account is disabled in Agora")
	}
	if !isNew && s.Cfg.NoMail() {
		if err := s.Store.UseRecoveryLinks(ctx, m.ID); err != nil {
			s.Log.Error("ending recovery links", "member", m.ID, "err", err)
		}
	}
	if approval != nil {
		room, err := s.Store.FinishApproval(ctx, *approval, m.ID)
		if err != nil {
			s.Log.Error("joining the invite's room", "member", m.ID, "err", err)
		}
		s.Log.Info("member joined by invite", "member", m.ID, "invite", approval.InviteID+approval.RoomInviteID+approval.SetupLinkID, "room", room)
	}
	return nil
}
