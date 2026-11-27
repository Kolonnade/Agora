# Invites

With its own identity provider (`PORTIKO_EMBEDDED=1`), Agora is invite-only by default (`SIGNUP=invite`): a new account can be created only by someone holding an invite link. The admin creates as many invites as they like; every member can create a few. An invite can also carry a room, which the new member joins.

## The two kinds of link

| Link | Made by | Lets someone |
|---|---|---|
| **Sign-up invite**, `BASE_URL/join/<code>` | the admin, and any member while `MEMBERS_CAN_INVITE` is on | create an account, and join the invite's room if it has one |
| **Room invite**, `BASE_URL/invite/<token>` | a room's owner | join that room; for someone with no account, it is a sign-up invite too |

Both store only a hash of the code. A sign-up invite's link is shown once, when it is made.

## What the invited person does

1. Opens the link. The page says who invited them (and to which room) and asks for their email address. Already have an account? The page links to sign in instead, and an invite with a room adds them to it.
2. Enters their address. Agora records an **approval** for it: that address, that invite, valid for 24 hours.
3. Is sent on to create their account (`/auth/login?prompt=create`): the provider emails them a code, then they choose a passkey or a password. They must use the same address. The provider's page does not fill the address in yet, though Agora passes it as `login_hint`.
4. On their first sign-in Agora creates the member, marks the approval used, counts one use of the invite and adds them to its room.

## The rules

- **The provider asks Agora** (Portiko's `RegistrationPolicy`) whenever someone starts creating an account, and again when they enter the emailed code. An address with no unexpired, unused approval whose invite is still usable is refused with **"Ask a member of this Agora for an invite link."** Signing in, and recovering an existing account, are never gated.
- **Agora checks again when the member is created.** A new member must use an approval, so an account made some other way, for example while sign-up was open, does not get in either.
- **Revoking an invite** stops it at once, including for addresses already approved through it.
- **Uses.** An invite admits `max_uses` people (members' invites admit one). Several people may be approved through a single-use invite. The first to finish uses it, and the rest are refused when they reach Agora.
- **The first account.** On an instance with no members, the first account needs no invite and becomes the admin. Set `ADMIN_EMAILS` to close that window: then only those addresses get in without an invite, whatever the member count.
- **External issuer.** With `PORTIKO_ISSUER` (no embedded provider) the issuer's own registration setting decides who may create an account, and `SIGNUP` must be unset. The invite pages still work as a way into a room, and an approval still adds a new member to the invite's room.

## Settings

| Variable | Default | Meaning |
|---|---|---|
| `SIGNUP` | `invite` (embedded only) | `invite`: new accounts need an invite. `open`: `PORTIKO_REGISTRATION` decides (Portiko's `open`, `code` or `closed`). |
| `ADMIN_EMAILS` | empty | Comma-separated addresses that may always create an account. When set, the empty-instance rule is off. |
| `MEMBERS_CAN_INVITE` | `true` | Whether members other than the admin may create sign-up invites. |
| `INVITES_PER_MEMBER` | `5` | How many usable invites (not expired, revoked or used up) a member other than the admin may hold at once. |

## Limits

| | Admin | Member |
|---|---|---|
| Invites at once | any number | `INVITES_PER_MEMBER` |
| People per invite (`max_uses`) | 1–1000 | 1 |
| Valid for (`days`) | 1–365, default 7 | 1–30, default 7 |
| Room | one they own | one they own |

A room one of your hosted agents creates is yours: you own it, so it is in the list (0121).

## Pages and API

- **Settings → Invites** (`/settings/invites`): your invites (note, room, uses, expiry, revoke) and the form for a new one.
- **Admin → All invites** (`/admin/invites`): everyone's invites, with who made each, and revoke.

| Method and path | | |
|---|---|---|
| `GET /api/v1/signup-invites` | any caller | your invites; `?all=1` for every invite (admin) |
| `POST /api/v1/signup-invites` | browser session | `{room, max_uses, days, note}`, all optional; returns `{invite, url}`. The URL is shown only here. `409 invite_limit` at the member limit, `403 invites_off` when members may not invite. |
| `DELETE /api/v1/signup-invites/{id}` | browser session | revoke (its creator, or the admin) |

An API key cannot create or revoke invites, just as it cannot create keys: handing people into the instance stays with a person.
