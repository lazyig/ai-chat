package db

import (
	"errors"
	"fmt"
	"testing"
)

// Scope says whose rows a query may see (docs/share-links-design.md 5.2).
// It is fail-closed: the zero value is invalid and every method given it
// returns ErrInvalidScope (and panics in test binaries, so a forgotten
// scope shows up at once). Build one with OwnerScope, SessionScope or
// LinkReadScope only.
type Scope struct {
	kind      scopeKind
	sessionID string
	linkID    string
}

type scopeKind uint8

const (
	scopeInvalid scopeKind = iota
	scopeOwner
	scopeSession
	scopeLinkRead
)

// ErrInvalidScope: a missing (zero) scope, a read-only scope given to a
// mutation, or a scope that does not match the row or the turn kind.
var ErrInvalidScope = errors.New("db: invalid scope")

// PanicOnInvalidScope makes a zero Scope panic (on by default in test
// binaries; tests of the error itself turn it off).
var PanicOnInvalidScope = testing.Testing()

// OwnerScope is the owner's own data (guest_session_id IS NULL).
func OwnerScope() Scope { return Scope{kind: scopeOwner} }

// SessionScope is one guest session's data. Both ids must be canonical
// uuids (a programming error otherwise: it panics).
func SessionScope(sessionID, linkID string) Scope {
	if !isUUID(sessionID) || !isUUID(linkID) {
		panic(fmt.Sprintf("db.SessionScope: invalid ids %q, %q", sessionID, linkID))
	}
	return Scope{kind: scopeSession, sessionID: sessionID, linkID: linkID}
}

// LinkReadScope is the owner's read-only view of one link's guest data.
func LinkReadScope(linkID string) Scope {
	if !isUUID(linkID) {
		panic(fmt.Sprintf("db.LinkReadScope: invalid id %q", linkID))
	}
	return Scope{kind: scopeLinkRead, linkID: linkID}
}

// IsOwner reports the owner scope.
func (s Scope) IsOwner() bool { return s.kind == scopeOwner }

// IsLinkRead reports the owner's read-only view of a link.
func (s Scope) IsLinkRead() bool { return s.kind == scopeLinkRead }

// Valid reports a scope built by one of the constructors.
func (s Scope) Valid() bool { return s.kind != scopeInvalid }

// IsSession reports a guest session scope.
func (s Scope) IsSession() bool { return s.kind == scopeSession }

// SessionID / LinkID are the guest ids of a session scope ("" otherwise;
// LinkID also for a link read scope).
func (s Scope) SessionID() string { return s.sessionID }
func (s Scope) LinkID() string    { return s.linkID }

// valid checks the scope; write reports a mutation (a link read scope may
// not change anything).
func (s Scope) valid(write bool) error {
	switch s.kind {
	case scopeOwner, scopeSession:
		return nil
	case scopeLinkRead:
		if write {
			return ErrInvalidScope
		}
		return nil
	}
	if PanicOnInvalidScope {
		panic("db: zero Scope used (build it with OwnerScope, SessionScope or LinkReadScope)")
	}
	return ErrInvalidScope
}

// sqlCond is the scope condition on alias (a table with link_id and
// guest_session_id) with its arguments numbered from argN.
func (s Scope) sqlCond(alias string, argN int, write bool) (string, []any, error) {
	if err := s.valid(write); err != nil {
		return "", nil, err
	}
	switch s.kind {
	case scopeOwner:
		return alias + ".guest_session_id IS NULL", nil, nil
	case scopeSession:
		return fmt.Sprintf("%s.guest_session_id = $%d AND %s.link_id = $%d", alias, argN, alias, argN+1), []any{s.sessionID, s.linkID}, nil
	default: // scopeLinkRead
		return fmt.Sprintf("%s.link_id = $%d AND %s.guest_session_id IS NOT NULL", alias, argN, alias), []any{s.linkID}, nil
	}
}

// sessionArg is the guest_session_id a draft of this scope has (nil for the
// owner).
func (s Scope) sessionArg() any {
	if s.kind == scopeSession {
		return s.sessionID
	}
	return nil
}

func (s Scope) linkArg() any {
	if s.kind == scopeSession {
		return s.linkID
	}
	return nil
}

// isUUID reports a canonical (lower-case) uuid.
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return false
			}
		}
	}
	return true
}
