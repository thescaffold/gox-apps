package account

import (
	"context"
	"errors"
	"strings"

	"gorm.io/gorm"

	identityworkspace "github.com/thescaffold/gox-apps/libs/identity/app/workspace"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/org"
	"github.com/thescaffold/gox-packages/libs/core/utils"
)

// CreateWorkspaceWithoutOwner makes the workspace id for the app clientID with nobody in it: a host
// that provisions organisations itself (an operator approves a school, say) makes it here and
// brings its first owner in with invitation.InviteFirstOwner, so whoever approved it never holds a
// seat. handle must be valid and free.
//
// It is safe to repeat: when the workspace id already exists it is returned as it is, so an
// interrupted provisioning run can start again.
func (s *Service) CreateWorkspaceWithoutOwner(ctx context.Context, id, clientID, name, handle, region string) (Workspace, error) {
	name, handle = strings.TrimSpace(name), strings.ToLower(strings.TrimSpace(handle))
	if id == "" || len(id) > 36 || clientID == "" {
		return Workspace{}, errors.New("account: a workspace needs its id and its app")
	}
	if name == "" || len([]rune(name)) > 80 {
		return Workspace{}, errors.New("account: a workspace name is 1-80 characters")
	}
	if err := org.ValidHandle(handle); err != nil {
		return Workspace{}, err
	}
	r, err := org.Region(region)
	if err != nil {
		return Workspace{}, err
	}
	var out Workspace
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var w identityworkspace.Workspace
		err := tx.Where(`"id" = ?`, id).First(&w).Error
		if err == nil {
			out = Workspace{ID: w.Id, Name: w.Name}
			if w.Handle != nil {
				out.Handle = *w.Handle
			}
			if w.Region != nil {
				out.Region = *w.Region
			}
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		var n int64
		if err := tx.Table(`"IdentityWorkspaces"`).Where(`lower("handle") = ?`, handle).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return org.ErrHandleTaken
		}
		w = identityworkspace.Workspace{ClientId: clientID, Name: name, Slug: utils.Reference("WS", 16), Handle: &handle, Region: &r}
		w.Id = id
		if err := tx.Create(&w).Error; err != nil {
			return err
		}
		out = Workspace{ID: id, Name: name, Handle: handle, Region: r}
		return nil
	})
	if org.IsHandleConflict(err) {
		return Workspace{}, org.ErrHandleTaken
	}
	return out, err
}
