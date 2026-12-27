package account

import (
	"context"
	"errors"
	"strings"

	"gorm.io/gorm"

	identityucw "github.com/thescaffold/gox-apps/libs/identity/app/userclientworkspace"
	identityworkspace "github.com/thescaffold/gox-apps/libs/identity/app/workspace"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/org"
	"github.com/thescaffold/gox-packages/libs/core/utils"
)

// Workspaces made and joined on someone's behalf, server-side (a reseller's API creates a
// customer's organization and adds its people; POST /my/workspaces does it for the caller).

var (
	ErrRole        = errors.New("account: not one of the workspace's seat roles")
	ErrMember      = errors.New("account: already a member of the workspace")
	ErrNoWorkspace = errors.New("account: no such workspace")
)

// Workspace is what CreateWorkspace made.
type Workspace struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Handle string `json:"handle"`
	Region string `json:"region"`
}

// CreateWorkspace makes a workspace owned by ownerID for the app clientID: the name (1-80
// characters), a handle (validated and free; "" derives one from the name) and a region ("" the
// default), as POST /my/workspaces does. The per-person workspace limit is the caller's to keep.
func (s *Service) CreateWorkspace(ctx context.Context, ownerID, clientID, name, handle, region string) (Workspace, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 80 {
		return Workspace{}, errors.New("account: a workspace name is 1-80 characters")
	}
	if ownerID == "" || clientID == "" {
		return Workspace{}, errors.New("account: a workspace needs its owner and its app")
	}
	r, err := org.Region(region)
	if err != nil {
		return Workspace{}, err
	}
	var out Workspace
	for attempt := 1; ; attempt++ {
		out, err = s.createWorkspace(ctx, ownerID, clientID, name, handle, r, attempt > 1)
		// a handle made from the name can be taken by another workspace between the lookup and
		// the insert: pick again (a wanted handle is reported taken)
		if !org.IsHandleConflict(err) {
			return out, err
		}
		if strings.TrimSpace(handle) != "" {
			return Workspace{}, org.ErrHandleTaken
		}
		if attempt == org.HandleAttempts {
			return Workspace{}, err
		}
	}
}

func (s *Service) createWorkspace(ctx context.Context, ownerID, clientID, name, handle, r string, lostRace bool) (Workspace, error) {
	var out Workspace
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		h := strings.ToLower(strings.TrimSpace(handle))
		if h != "" {
			if err := org.ValidHandle(h); err != nil {
				return err
			}
			var n int64
			if err := tx.Table(`"IdentityWorkspaces"`).Where(`lower("handle") = ?`, h).Count(&n).Error; err != nil {
				return err
			}
			if n > 0 {
				return org.ErrHandleTaken
			}
		} else {
			var err error
			pick := org.FreeHandle
			if lostRace {
				pick = org.FreeHandleRandom
			}
			if h, err = pick(ctx, tx, org.HandleFor(name)); err != nil {
				return err
			}
		}
		ws := &identityworkspace.Workspace{UserId: ownerID, ClientId: clientID, Name: name, Slug: utils.Reference("WS", 16), Handle: &h, Region: &r}
		if err := tx.Create(ws).Error; err != nil {
			return err
		}
		owner := "owner"
		if err := tx.Create(&identityucw.UserClientWorkspace{UserId: ownerID, ClientId: clientID, WorkspaceId: ws.Id, Status: &owner}).Error; err != nil {
			return err
		}
		out = Workspace{ID: ws.Id, Name: name, Handle: h, Region: r}
		return nil
	})
	return out, err
}

// AddToWorkspace makes userID a member of workspace ws with one of the seat roles below owner
// (org.SeatRoles), for the workspace's own app.
func (s *Service) AddToWorkspace(ctx context.Context, ws, userID, role string) error {
	ok := false
	for _, r := range org.SeatRoles()[1:] {
		if r == role {
			ok = true
		}
	}
	if !ok {
		return ErrRole
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var w identityworkspace.Workspace
		if err := tx.Where(`"id" = ?`, ws).First(&w).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNoWorkspace
			}
			return err
		}
		var n int64
		if err := tx.Model(&identityucw.UserClientWorkspace{}).Where(`"user_id" = ? AND "workspace_id" = ?`, userID, ws).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrMember
		}
		return tx.Create(&identityucw.UserClientWorkspace{UserId: userID, ClientId: w.ClientId, WorkspaceId: ws, Status: &role}).Error
	})
}
