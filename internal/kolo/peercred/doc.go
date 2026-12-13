// Package peercred reads the uid of the process at the other end of a
// Unix socket, so kolo's local sockets (runtime hosts, Belfry's local
// tier) talk only to the same user.
package peercred
