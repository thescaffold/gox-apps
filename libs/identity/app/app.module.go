package app

import (
	"github.com/awesome-goose/goose/modules/sql"
	"github.com/awesome-goose/goose/types"
	identityapikey "github.com/thescaffold/gox-apps/libs/identity/app/apikey"
	identityattribute "github.com/thescaffold/gox-apps/libs/identity/app/attribute"
	identityauth "github.com/thescaffold/gox-apps/libs/identity/app/auth"
	identityclient "github.com/thescaffold/gox-apps/libs/identity/app/client"
	identityclientlog "github.com/thescaffold/gox-apps/libs/identity/app/clientlog"
	identitydevice "github.com/thescaffold/gox-apps/libs/identity/app/device"
	identitydevicelog "github.com/thescaffold/gox-apps/libs/identity/app/devicelog"
	identitydevicesession "github.com/thescaffold/gox-apps/libs/identity/app/devicesession"
	identityinvitation "github.com/thescaffold/gox-apps/libs/identity/app/invitation"
	identityinvite "github.com/thescaffold/gox-apps/libs/identity/app/invite"
	identityorg "github.com/thescaffold/gox-apps/libs/identity/app/org"
	identitypermission "github.com/thescaffold/gox-apps/libs/identity/app/permission"
	identitypermissiontype "github.com/thescaffold/gox-apps/libs/identity/app/permissiontype"
	identityprovider "github.com/thescaffold/gox-apps/libs/identity/app/provider"
	identityproviderlog "github.com/thescaffold/gox-apps/libs/identity/app/providerlog"
	identitypushtoken "github.com/thescaffold/gox-apps/libs/identity/app/pushtoken"
	identityrole "github.com/thescaffold/gox-apps/libs/identity/app/role"
	identityroletype "github.com/thescaffold/gox-apps/libs/identity/app/roletype"
	identitytoken "github.com/thescaffold/gox-apps/libs/identity/app/token"
	identityuser "github.com/thescaffold/gox-apps/libs/identity/app/user"
	identityucw "github.com/thescaffold/gox-apps/libs/identity/app/userclientworkspace"
	identityuserkey "github.com/thescaffold/gox-apps/libs/identity/app/userkey"
	identityworkspace "github.com/thescaffold/gox-apps/libs/identity/app/workspace"
	"github.com/thescaffold/gox-apps/libs/identity/migrations"
	"github.com/thescaffold/gox-packages/libs/core/module"
)

var Migrations = []sql.Migration{
	&migrations.CreateIdentityUsers{},
	&migrations.CreateIdentityClients{},
	&migrations.CreateIdentityClientLogs{},
	&migrations.CreateIdentityWorkspaces{},
	&migrations.CreateIdentityUserClientWorkspaces{},
	&migrations.CreateIdentityRoleTypes{},
	&migrations.CreateIdentityRoles{},
	&migrations.CreateIdentityPermissionTypes{},
	&migrations.CreateIdentityPermissions{},
	&migrations.CreateIdentityTokens{},
	&migrations.CreateIdentityDevices{},
	&migrations.CreateIdentityDeviceLogs{},
	&migrations.CreateIdentityDeviceSessions{},
	&migrations.CreateIdentityAttributes{},
	&migrations.CreateIdentityInvites{},
	&migrations.CreateIdentityProviders{},
	&migrations.CreateIdentityProviderLogs{},
	&migrations.CreateIdentityApiKeys{},
	&migrations.CreateIdentityTeamsRoles{},
	&migrations.CreateIdentityOrgEvents{},
	&migrations.CreateIdentityOtps{},
	&migrations.CreateIdentitySsoConnections{},
	&migrations.CreateIdentitySsoRecoveries{},
	&migrations.CreateIdentityUserRevocations{},
	// Phase 4 schema alignment — adds TS-side columns alongside existing gox
	// columns (User.ref+type, Permission.role_type_id+permission_type_id,
	// Provider.key+name+desc+..., Device.os+agent+engine+cpu, DeviceLog.ip+
	// country+region+city+area). Idempotent ALTER TABLE ADD COLUMN IF NOT
	// EXISTS — safe to rerun against partially-aligned databases.
	&migrations.AlignIdentityWithNtx{},
	// PLAN M1-03: credentials at rest.
	&migrations.HashRefreshTokens{},
	&migrations.EncryptProviderTokens{},
	&migrations.ScrubProviderLogTokens{},
	// PLAN M1-40: a device session remembers its client.
	&migrations.DeviceSessionClient{},
	// U-S20: two-factor sign-in (pkg/mfa).
	&migrations.CreateIdentityMfa{},
	// U-S22: a person's SSH and signing keys (pkg/userkey).
	&migrations.CreateIdentityUserKeys{},
	// P0-U4: a readable workspace handle and its data region.
	&migrations.WorkspaceHandleRegion{},
	// PLT-03: invitations by email and link (pkg/invitation).
	&migrations.CreateIdentityInvitations{},
	// U-S21: SAML 2.0 connections and their replay record (pkg/sso/saml.go).
	&migrations.SsoSaml{},
	// U5: an app install's push token (pkg/pushtoken).
	&migrations.CreateIdentityPushTokens{},
	// V0-14: a workspace's maximum API key life (pkg/apikey expiry.go).
	&migrations.CreateIdentityKeyPolicies{},
	// V0-15, V4-03: a device session's address, last use and SAML session.
	&migrations.DeviceSessionDetails{},
	&migrations.DeviceSessionAuthMethod{},
	// V4-03: the SAML service provider's signing key, and signed AuthnRequests per connection.
	&migrations.SsoSamlSigning{},
	// Rate limits and lockouts (pkg/abuse, IDENTITY_ABUSE_CONTROL).
	&migrations.CreateIdentityAbuseControl{},
	// Proof-of-work challenges already used (pkg/pow, IDENTITY_POW_REQUIRED).
	&migrations.CreateIdentityPowSpent{},
	// Who accepted which legal document and version (pkg/legal).
	&migrations.CreateIdentityLegalAcceptances{},
	// When a closed account may be erased (pkg/deletion).
	&migrations.UserPurgeAt{},
	// The record of data exports (pkg/export).
	&migrations.CreateIdentityExports{},
	// Refresh-token families, spend and idle (IDENTITY_REFRESH_ROTATION).
	&migrations.RefreshTokenRotation{},
	// The devices each person signed in from (IDENTITY_NEW_DEVICE_NOTICE).
	&migrations.CreateIdentityKnownDevices{},
	// Roles held over a unit, built-in role keys, host-defined unit kinds (org.SetRules).
	&migrations.IdentityScopedRoles{},
	&migrations.IdentityInvitationRoles{},
	// Which workspace a session is for (pkg/entry).
	&migrations.SessionEntry{},
	&migrations.CreateIdentityPhones{},
	&migrations.MfaPolicyScope{},
	// Handing a sign-in over to a workspace's other address (entry.Rules.Handoff).
	&migrations.CreateIdentityHandoffs{},
	&migrations.UsersByEmail{},
	&migrations.OpenInvitationsByEmail{},
	// Whose second factor was reset (mfa.Reset).
	&migrations.CreateIdentityMfaResets{},
	// Accounts with a username and PIN, and no email address (pkg/username).
	&migrations.CreateIdentityUsernames{},
	&migrations.UsersWithoutEmail{},
}

type AppModule struct{}

func (m *AppModule) Imports() []types.Module {
	return []types.Module{
		// TranslationPaths mirror TS index.ts `paths = [translations/en/ntx/apps/${name}.yaml]`;
		// CoreModule.Boot pre-loads them so translate() resolves real strings.
		module.New(module.CoreConfig{
			TranslationPaths: Paths,
		}),
		sql.Child(&sql.Config{Migrations: Migrations}),
		&identityuser.UserModule{},
		&identityclient.ClientModule{},
		&identityclientlog.ClientLogModule{},
		&identityworkspace.WorkspaceModule{},
		&identityapikey.ApiKeyModule{},
		&identityuserkey.UserKeyModule{},
		&identitypushtoken.PushTokenModule{},
		&identityinvitation.InvitationModule{},
		&identityorg.OrgModule{},
		&identityucw.UserClientWorkspaceModule{},
		&identityroletype.RoleTypeModule{},
		&identityrole.RoleModule{},
		&identitypermissiontype.PermissionTypeModule{},
		&identitypermission.PermissionModule{},
		&identitytoken.TokenModule{},
		&identitydevice.DeviceModule{},
		&identitydevicelog.DeviceLogModule{},
		&identitydevicesession.DeviceSessionModule{},
		&identityattribute.AttributeModule{},
		&identityauth.AuthModule{},
		&identityinvite.InviteModule{},
		&identityprovider.ProviderModule{},
		&identityproviderlog.ProviderLogModule{},
		ROUTES,
	}
}

func (m *AppModule) Exports() []any { return []any{&AppService{}} }

func (m *AppModule) Declarations() []any {
	return []any{&AppController{}, &AppService{}}
}
