package org

import (
	"context"
	"slices"
	"sync"
)

// What of the organisation can be read through /org.
const (
	// ReadMembers: who is in the workspace and in each team, with their addresses.
	ReadMembers = "org.members.read"
	// ReadTeams: the teams themselves.
	ReadTeams = "org.teams.read"
	// ReadRoles: the custom roles and who holds them.
	ReadRoles = "org.roles.read"
)

// Reach is how much of the organisation a person may read: all of it, or what concerns some teams.
// The zero Reach is nothing.
type Reach struct {
	All bool
	// Teams are team ids, each one beneath another listed too (see Below).
	Teams []string
}

// None reports whether there is nothing to read.
func (r Reach) None() bool { return !r.All && len(r.Teams) == 0 }

// Has reports whether a team is within reach.
func (r Reach) Has(teamID string) bool { return r.All || slices.Contains(r.Teams, teamID) }

// Reader answers how much of what (ReadMembers, ReadTeams, ReadRoles) userID may read in ws. It is
// asked about members of the workspace only, those who manage it included.
type Reader func(ctx context.Context, ws, userID, what string) (Reach, error)

var reader struct {
	mu sync.RWMutex
	fn Reader
}

// SetReader installs the host's reader, for a workspace whose people must not all see each other
// (a school's pupils, say). With none, and after nil, any member reads the members and teams, and
// those who manage roles read the roles.
func SetReader(fn Reader) {
	reader.mu.Lock()
	reader.fn = fn
	reader.mu.Unlock()
}

// Reads answers how much of what userID may read in ws.
func (s *Service) Reads(ctx context.Context, ws, userID, what string) (Reach, error) {
	reader.mu.RLock()
	fn := reader.fn
	reader.mu.RUnlock()
	if fn == nil && what == ReadRoles {
		ok, err := s.Allowed(ctx, ws, userID, ManageRoles)
		return Reach{All: ok}, err
	}
	if ok, err := s.IsMember(ctx, ws, userID); err != nil || !ok {
		return Reach{}, err
	}
	if fn == nil {
		return Reach{All: true}, nil
	}
	return fn(ctx, ws, userID, what)
}

// orNone keeps an IN list valid when there is nothing in it.
func orNone(ids []string) []string {
	if len(ids) == 0 {
		return []string{""}
	}
	return ids
}
