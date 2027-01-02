package org

import (
	"context"
	"errors"
	"os"
	"strings"
)

// SelfServiceEnv switches self-service workspaces off when "false" or "0".
const SelfServiceEnv = "IDENTITY_SELF_SERVICE_WORKSPACES"

// ErrNoSelfService: this host's operators make its workspaces and choose their addresses.
var ErrNoSelfService = errors.New("organisations are set up for you here; ask for an invitation")

// SelfService reports whether people make workspaces themselves: one at sign-up, more with
// POST /my/workspaces and POST /workspace, and their handles changed by their owners. It is on
// unless IDENTITY_SELF_SERVICE_WORKSPACES is "false" or "0", for a host whose workspaces are made
// by its operators (account.CreateWorkspaceWithoutOwner) and joined by invitation.
func SelfService() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(SelfServiceEnv)))
	return v != "false" && v != "0"
}

// AssignHandle changes a workspace's handle on the host's own authority (its operators'), with no
// check of who asks: the caller has made it. SetHandle is what a workspace's owners use.
func (s *Service) AssignHandle(ctx context.Context, ws, handle string) error {
	handle = strings.ToLower(strings.TrimSpace(handle))
	if err := ValidHandle(handle); err != nil {
		return err
	}
	res := s.DB.WithContext(ctx).Exec(`UPDATE "IdentityWorkspaces" SET "handle" = ?, "updated_at" = now() WHERE "id" = ? AND "deleted_at" IS NULL`, handle, ws)
	if IsHandleConflict(res.Error) {
		return ErrHandleTaken
	}
	if res.Error == nil && res.RowsAffected == 0 {
		return ErrNotFound
	}
	return res.Error
}
