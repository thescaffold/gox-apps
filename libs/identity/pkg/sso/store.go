package sso

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/crewjam/saml"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Directory is what identity needs to know about a company that it cannot
// know itself. The host (which owns the company's team data) implements it
// and registers it with SetDirectory. With no directory registered no domain
// can be claimed, so SSO cannot be enabled by accident.
type Directory interface {
	// OwnsDomain reports whether the workspace has verified control of the
	// email domain. Without this check any workspace could claim someone
	// else's domain and lock their people out.
	OwnsDomain(ctx context.Context, workspaceID, domain string) (bool, error)
	// Invited reports whether the email has been invited to (or is already a
	// member of) the workspace. SSO never admits anyone who is not.
	Invited(ctx context.Context, workspaceID, email string) (bool, error)
	// Joined is called after a successful SSO sign-in, to complete the
	// membership (accept the invitation, grant the mailbox). Idempotent. ctx
	// carries the client the person signs in with (ClientIDFrom): a new
	// membership belongs to it.
	Joined(ctx context.Context, workspaceID, userID, email string) error
}

type clientKey struct{}

// WithClientID puts the client a sign-in is for on ctx, for Directory.Joined.
func WithClientID(ctx context.Context, clientID string) context.Context {
	return context.WithValue(ctx, clientKey{}, clientID)
}

// ClientIDFrom is the client a sign-in is for ("" when ctx carries none).
func ClientIDFrom(ctx context.Context) string {
	v, _ := ctx.Value(clientKey{}).(string)
	return v
}

var directory Directory

// SetDirectory registers the host's Directory.
func SetDirectory(d Directory) { directory = d }

// CurrentDirectory returns the registered Directory, or nil.
func CurrentDirectory() Directory { return directory }

// Connection is one workspace's identity-provider registration. Protocol is
// ProtocolOIDC (Issuer, client id and sealed secret) or ProtocolSAML (Issuer
// is the IdP's entity id; the IdP metadata is kept, and its URL when it came
// from one).
type Connection struct {
	ID           string          `gorm:"column:id;primaryKey" json:"id"`
	WorkspaceID  string          `gorm:"column:workspace_id" json:"workspaceId"`
	Protocol     string          `gorm:"column:protocol" json:"protocol"`
	Issuer       string          `gorm:"column:issuer" json:"issuer"`
	OIDCClientID string          `gorm:"column:oidc_client_id" json:"clientId"`
	SecretSealed string          `gorm:"column:client_secret_sealed" json:"-"`
	DomainsJSON  json.RawMessage `gorm:"column:domains;type:jsonb" json:"-"`
	Enforce      bool            `gorm:"column:enforce" json:"enforce"`
	// SAML only.
	SAMLMetadataURL string `gorm:"column:saml_metadata_url" json:"metadataUrl"`
	SAMLMetadata    string `gorm:"column:saml_metadata" json:"-"`
	// SignRequests signs this connection's AuthnRequests with the service provider's key (V4-03).
	SignRequests bool      `gorm:"column:sign_requests" json:"signRequests"`
	CreatedAt    time.Time `gorm:"column:created_at" json:"createdAt"`
	UpdatedAt    time.Time `gorm:"column:updated_at" json:"updatedAt"`
}

// TableName is the connections table.
func (Connection) TableName() string { return "IdentitySsoConnections" }

// SAML reports whether the connection speaks SAML 2.0.
func (c Connection) SAML() bool { return c.Protocol == ProtocolSAML }

// Domains decodes the claimed email domains.
func (c Connection) Domains() []string {
	var d []string
	_ = json.Unmarshal(c.DomainsJSON, &d)
	return d
}

// Fingerprint names the settings a sign-in with the connection depends on: it changes when they
// do, so a sign-in made with one proves only those. Domains are not part of it. Metadata read
// from a URL counts by its URL, since it is read again as the provider changes it.
func (c Connection) Fingerprint() string {
	metadata := c.SAMLMetadata
	if c.SAMLMetadataURL != "" {
		metadata = ""
	}
	b, _ := json.Marshal([]any{c.Protocol, c.Issuer, c.OIDCClientID, c.SecretSealed, c.SAMLMetadataURL, metadata, c.SignRequests})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Store persists connections.
type Store struct {
	DB *gorm.DB
	// LookupTXT and Now are seams for tests; nil means the real resolver and clock.
	LookupTXT func(ctx context.Context, name string) ([]string, error)
	Now       func() time.Time
}

// ErrNotFound is returned when no connection matches.
var ErrNotFound = errors.New("sso: no connection")

// ForWorkspace returns a workspace's connection.
func (s *Store) ForWorkspace(ctx context.Context, workspaceID string) (*Connection, error) {
	var c Connection
	err := s.DB.WithContext(ctx).Where("workspace_id = ?", workspaceID).Take(&c).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	return &c, err
}

// ByID returns a connection by id.
func (s *Store) ByID(ctx context.Context, id string) (*Connection, error) {
	var c Connection
	err := s.DB.WithContext(ctx).Where("id = ?", id).Take(&c).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	return &c, err
}

// ForEmail finds the connection that owns an email's domain.
func (s *Store) ForEmail(ctx context.Context, email string) (*Connection, error) {
	dom := EmailDomain(email)
	if dom == "" {
		return nil, ErrNotFound
	}
	var c Connection
	err := s.DB.WithContext(ctx).Where("domains @> ?::jsonb", `["`+dom+`"]`).Take(&c).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	return &c, err
}

// Enforced reports whether the email's company requires SSO (password and
// code sign-in are refused for it).
func (s *Store) Enforced(ctx context.Context, email string) bool {
	c, err := s.ForEmail(ctx, email)
	if err != nil || !c.Enforce {
		return false
	}
	// A DNS-proven recovery lifts enforcement for that address for a while.
	return !s.recoveryGranted(ctx, email)
}

// OwnedDomains are the connection's domains its workspace still owns
// (Directory.OwnsDomain): a domain claimed when the connection was saved and
// since lost is nobody's to sign people in with.
func OwnedDomains(ctx context.Context, c *Connection) ([]string, error) {
	dir := CurrentDirectory()
	if dir == nil {
		return nil, nil
	}
	var out []string
	for _, d := range c.Domains() {
		ok, err := dir.OwnsDomain(ctx, c.WorkspaceID, d)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, d)
		}
	}
	return out, nil
}

// OwnerForEmail is ForEmail among the workspaces that own the email's domain now.
func (s *Store) OwnerForEmail(ctx context.Context, email string) (*Connection, error) {
	dom := EmailDomain(email)
	if dom == "" {
		return nil, ErrNotFound
	}
	want, _ := json.Marshal([]string{dom})
	var all []Connection
	if err := s.DB.WithContext(ctx).Where("domains @> ?::jsonb", string(want)).Order("created_at").Find(&all).Error; err != nil {
		return nil, err
	}
	dir := CurrentDirectory()
	if dir == nil {
		return nil, ErrNotFound
	}
	for i := range all {
		ok, err := dir.OwnsDomain(ctx, all[i].WorkspaceID, dom)
		if err != nil {
			return nil, err
		}
		if ok {
			return &all[i], nil
		}
	}
	return nil, ErrNotFound
}

// EnforcedIn: see the package's EnforcedIn.
func (s *Store) EnforcedIn(ctx context.Context, workspaceID, email string) (bool, error) {
	c, err := s.ForWorkspace(ctx, workspaceID)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !c.Enforce {
		return false, nil
	}
	owned, err := OwnedDomains(ctx, c)
	if err != nil {
		return false, err
	}
	dom := EmailDomain(email)
	for _, d := range owned {
		if d == dom {
			return !s.recoveryGranted(ctx, email), nil
		}
	}
	return false, nil
}

// Change is an edit of a workspace's connection, for SetObserver.
type Change struct {
	Action      string // sso.connection.save, sso.connection.delete, sso.key.stage, sso.key.activate, sso.key.cancel
	WorkspaceID string
	ActorID     string // WithActor
	Protocol    string
	Issuer      string
	Domains     []string
	Enforce     bool
}

var observer func(ctx context.Context, tx *gorm.DB, c Change) error

// SetObserver registers the host's recorder of changes (an audit log). It runs
// in the change's transaction: its error undoes the change.
func SetObserver(f func(ctx context.Context, tx *gorm.DB, c Change) error) { observer = f }

type actorKey struct{}

// WithActor puts who makes a change on ctx, for the observer.
func WithActor(ctx context.Context, userID string) context.Context {
	return context.WithValue(ctx, actorKey{}, userID)
}

func changed(ctx context.Context, tx *gorm.DB, c Change) error {
	if observer == nil {
		return nil
	}
	c.ActorID, _ = ctx.Value(actorKey{}).(string)
	return observer(ctx, tx, c)
}

// Save inserts or replaces a workspace's connection.
func (s *Store) Save(ctx context.Context, c *Connection) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := save(tx, c); err != nil {
			return err
		}
		return changed(ctx, tx, Change{Action: "sso.connection.save", WorkspaceID: c.WorkspaceID, Protocol: c.Protocol, Issuer: c.Issuer, Domains: c.Domains(), Enforce: c.Enforce})
	})
}

// StopEnforcing makes single sign-on optional and leaves the rest of the connection as it is. It
// needs neither the provider nor the domains, so a workspace whose provider is down can let its
// people in. ErrNotFound when there is no connection; one that is optional already stays so.
func (s *Store) StopEnforcing(ctx context.Context, workspaceID string) (*Connection, error) {
	var c Connection
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("workspace_id = ?", workspaceID).Take(&c).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNotFound
		}
		if err != nil || !c.Enforce {
			return err
		}
		c.Enforce, c.UpdatedAt = false, time.Now().UTC()
		if err := tx.Model(&Connection{}).Where("id = ?", c.ID).Updates(map[string]any{"enforce": false, "updated_at": c.UpdatedAt}).Error; err != nil {
			return err
		}
		return changed(ctx, tx, Change{Action: "sso.connection.save", WorkspaceID: c.WorkspaceID, Protocol: c.Protocol, Issuer: c.Issuer, Domains: c.Domains(), Enforce: false})
	})
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func save(tx *gorm.DB, c *Connection) error {
	var existing Connection
	err := tx.Where("workspace_id = ?", c.WorkspaceID).Take(&existing).Error
	now := time.Now().UTC()
	if c.Protocol == "" {
		c.Protocol = ProtocolOIDC
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.ID, c.CreatedAt, c.UpdatedAt = uuid.NewString(), now, now
		return tx.Create(c).Error
	}
	if err != nil {
		return err
	}
	c.ID, c.CreatedAt, c.UpdatedAt = existing.ID, existing.CreatedAt, now
	return tx.Save(c).Error
}

// Delete removes a workspace's connection (and with it any enforcement).
func (s *Store) Delete(ctx context.Context, workspaceID string) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Where("workspace_id = ?", workspaceID).Delete(&Connection{})
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		return changed(ctx, tx, Change{Action: "sso.connection.delete", WorkspaceID: workspaceID})
	})
}

// SPKeys is a workspace's SAML service-provider signing key (V4-03): the current
// one, and the next one a rotation staged, each a sealed PKCS#8 PEM key and its
// certificate (base64 DER). Sealing is the caller's (identity seals it like a
// provider secret).
type SPKeys struct {
	WorkspaceID   string     `gorm:"column:workspace_id;primaryKey"`
	KeySealed     string     `gorm:"column:key_sealed"`
	Cert          string     `gorm:"column:cert"`
	NextKeySealed string     `gorm:"column:next_key_sealed"`
	NextCert      string     `gorm:"column:next_cert"`
	CreatedAt     time.Time  `gorm:"column:created_at"`
	UpdatedAt     time.Time  `gorm:"column:updated_at"`
	RotatedAt     *time.Time `gorm:"column:rotated_at"`
}

// TableName is the service-provider keys table.
func (SPKeys) TableName() string { return "IdentitySsoSpKeys" }

// SPKeysFor returns a workspace's service-provider keys, or ErrNotFound.
func (s *Store) SPKeysFor(ctx context.Context, workspaceID string) (*SPKeys, error) {
	var k SPKeys
	err := s.DB.WithContext(ctx).Where("workspace_id = ?", workspaceID).Take(&k).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	return &k, err
}

// CreateSPKeys stores a workspace's first key; when one exists already (a
// concurrent first use), that one is kept and returned.
func (s *Store) CreateSPKeys(ctx context.Context, k *SPKeys) (*SPKeys, error) {
	now := time.Now().UTC()
	k.CreatedAt, k.UpdatedAt = now, now
	if err := s.DB.WithContext(ctx).Exec(`INSERT INTO "IdentitySsoSpKeys" ("workspace_id","key_sealed","cert","created_at","updated_at") VALUES (?,?,?,?,?) ON CONFLICT ("workspace_id") DO NOTHING`,
		k.WorkspaceID, k.KeySealed, k.Cert, now, now).Error; err != nil {
		return nil, err
	}
	return s.SPKeysFor(ctx, k.WorkspaceID)
}

// StageSPKey records the next key (replacing one staged and not activated).
func (s *Store) StageSPKey(ctx context.Context, workspaceID, keySealed, cert string) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Exec(`UPDATE "IdentitySsoSpKeys" SET "next_key_sealed" = ?, "next_cert" = ?, "updated_at" = ? WHERE "workspace_id" = ?`,
			keySealed, cert, time.Now().UTC(), workspaceID)
		if res.Error == nil && res.RowsAffected == 0 {
			return ErrNotFound
		}
		if res.Error != nil {
			return res.Error
		}
		return changed(ctx, tx, Change{Action: "sso.key.stage", WorkspaceID: workspaceID})
	})
}

// ActivateSPKey makes the staged key the one that signs; the old one is dropped.
func (s *Store) ActivateSPKey(ctx context.Context, workspaceID string) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := time.Now().UTC()
		res := tx.Exec(`UPDATE "IdentitySsoSpKeys" SET "key_sealed" = "next_key_sealed", "cert" = "next_cert",
			"next_key_sealed" = '', "next_cert" = '', "rotated_at" = ?, "updated_at" = ? WHERE "workspace_id" = ? AND "next_cert" <> ''`, now, now, workspaceID)
		if res.Error == nil && res.RowsAffected == 0 {
			return ErrNotFound
		}
		if res.Error != nil {
			return res.Error
		}
		return changed(ctx, tx, Change{Action: "sso.key.activate", WorkspaceID: workspaceID})
	})
}

// DropNextSPKey discards a staged key.
func (s *Store) DropNextSPKey(ctx context.Context, workspaceID string) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Exec(`UPDATE "IdentitySsoSpKeys" SET "next_key_sealed" = '', "next_cert" = '', "updated_at" = ? WHERE "workspace_id" = ?`,
			time.Now().UTC(), workspaceID)
		if res.Error != nil {
			return res.Error
		}
		return changed(ctx, tx, Change{Action: "sso.key.cancel", WorkspaceID: workspaceID})
	})
}

// ReplayCache records the SAML assertions a connection accepts, so that each
// is accepted once (crewjam/saml's AssertionReplayCache). It is in Postgres,
// so every server behind the ACS shares it.
func (s *Store) ReplayCache(connectionID string) saml.AssertionReplayCache {
	return &samlReplay{s: s, conn: connectionID}
}

type samlReplay struct {
	s    *Store
	conn string
}

func (r *samlReplay) Consume(assertionID string, expiresAt time.Time) error {
	now := time.Now().UTC()
	if r.s.Now != nil {
		now = r.s.Now().UTC()
	}
	db := r.s.DB
	// Records past their expiry can go: the assertion is refused by its
	// times by then. Keep a margin for clock skew.
	db.Exec(`DELETE FROM "IdentitySsoSamlAssertions" WHERE "expires_at" < ?`, now.Add(-time.Hour))
	if expiresAt.Before(now.Add(SAMLSkew)) {
		expiresAt = now.Add(SAMLSkew)
	}
	res := db.Exec(`INSERT INTO "IdentitySsoSamlAssertions" ("connection_id", "assertion_id", "expires_at", "created_at") VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		r.conn, assertionID, expiresAt.UTC(), now)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return saml.ErrAssertionReplayed
	}
	return nil
}

// EmailDomain returns the lower-cased domain of an address, or "".
func EmailDomain(email string) string {
	email = strings.ToLower(strings.TrimSpace(email))
	i := strings.LastIndex(email, "@")
	if i < 1 || i == len(email)-1 {
		return ""
	}
	return email[i+1:]
}
