package invite

import (
	"errors"

	flagsapp "github.com/thescaffold/gox-apps/libs/flags/app/flag"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/crud"
	"github.com/thescaffold/gox-packages/libs/core/i18n"
	"github.com/thescaffold/gox-packages/libs/core/utils"
)

// InviteController mirrors ntx-apps/libs/identity/src/api/invite/invite.controller.ts.
// Ported behaviour:
//   - morphs.beforeCreate: hydrate userId/clientId/workspaceId from context.
//   - hooks.beforeCreate: enforce per-workspace invite count limit (TS uses
//     FlagService.status; gox uses a static cap from defaultInviteLimit until
//     HTTP-wired).
//   - no afterDelete: revoking an invite never touches a membership.
type InviteController struct {
	crud.CrudResource[Invite, CreateInviteDto, UpdateInviteDto]

	entity *InviteEntity         `inject:""`
	flags  *flagsapp.FlagService `inject:""`
	lang   *i18n.Service         `inject:""`
}

const defaultInviteLimit = 50

func (c *InviteController) OnRegister() {
	c.Hydrate(c.entity, c.crudConfig())
	c.SetLang(c.lang)
}

// crudConfig is the invite resource's CRUD config: uniqueness, the create
// morph that stamps the inviter and workspace, and the invite-limit hook.
func (c *InviteController) crudConfig() crud.Config[Invite, CreateInviteDto, UpdateInviteDto] {
	return crud.Config[Invite, CreateInviteDto, UpdateInviteDto]{
		Name:       "invite",
		Searchable: []string{"ref"},
		Unique: func(d *CreateInviteDto) []utils.KeyValue {
			return []utils.KeyValue{{
				"workspace_id": d.WorkspaceId,
				"email":        d.Email,
			}}
		},
		Morphs: map[string]crud.MorphFn{
			crud.BeforeCreate: func(payload any, ctx ntxctx.NTXContext) (any, error) {
				p, ok := payload.(*CreateInviteDto)
				if !ok || p == nil {
					return nil, nil
				}
				if ctx.User != nil {
					if id, ok := ctx.User["id"].(string); ok && id != "" {
						p.UserId = id
					}
				}
				if ctx.Client != nil {
					if id, ok := ctx.Client["id"].(string); ok && id != "" {
						p.ClientId = id
					}
				}
				if ctx.Workspace != nil {
					if id, ok := ctx.Workspace["id"].(string); ok && id != "" {
						p.WorkspaceId = id
					}
				}
				return p, nil
			},
		},
		Hooks: map[string]crud.HookFn{
			crud.BeforeCreate: func(payload any, ctx ntxctx.NTXContext) error {
				p, ok := payload.(*CreateInviteDto)
				if !ok || p == nil || c.entity == nil {
					return nil
				}
				// TS-aligned: FlagService.status('apps.limits.user') gates first;
				// fall back to a static per-workspace cap so brand-new clients
				// without a registered flag row still see a sane limit.
				if c.flags != nil && !c.flags.Status("apps.limits.user", "user", p.UserId, p.ClientId, p.WorkspaceId) {
					return errors.New("apps.identity.invite.limit.error")
				}
				count, _ := c.entity.Count(`"workspace_id" = ?`, p.WorkspaceId)
				if count >= int64(defaultInviteLimit) {
					return errors.New("apps.identity.invite.limit.error")
				}
				return nil
			},
			// No AfterDelete cascade. Deleting an invite revokes an invitation; it
			// held no seat. The old cascade deleted the membership matching the
			// invite's UserId, which the create morph sets to the inviter, so
			// revoking an invite took away the inviter's own seat.
		},
	}
}
