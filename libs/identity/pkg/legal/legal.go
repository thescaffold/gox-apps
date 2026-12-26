// Package legal is the record of who accepted which legal document, and which
// version. A person accepts the person's documents (by default the Terms of
// Service and the Privacy Policy) at sign-up, or later at POST /legal/accept; a
// host records a workspace's (by default the Acceptable Use Policy and the Data
// Processing Addendum) with Record when an owner accepts them for it. The texts
// are the host's; this package only knows their ids, where they are published
// and their current versions.
//
// Versions are strings that order as they should, so use dates (2026-11-07). A
// new version does not by itself ask anyone again: once a version is made
// material (IDENTITY_LEGAL_<ID>_MATERIAL), an acceptance older than it no longer
// counts, and Due names the document again.
package legal

import (
	"context"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Default document ids.
const (
	Terms         = "terms"
	Privacy       = "privacy"
	AcceptableUse = "acceptable_use"
	DPA           = "dpa"
)

// Subjects: who accepts a document.
const (
	SubjectUser      = "user"
	SubjectWorkspace = "workspace"
)

// Where an acceptance was given (the context column); a host may use its own.
const (
	AtSignUp = "sign_up"
	AtSignIn = "sign_in"
	AtSetup  = "workspace_setup"
)

// FirstVersion is a document's version when neither the catalog nor the
// environment names one.
const FirstVersion = "1"

// RequiredEnv makes sign-up refuse a form that did not show the person's
// documents in their current versions.
const RequiredEnv = "IDENTITY_LEGAL_REQUIRED"

// Required reports whether IDENTITY_LEGAL_REQUIRED is true.
func Required() bool { return strings.EqualFold(strings.TrimSpace(os.Getenv(RequiredEnv)), "true") }

// Document is one legal document as it stands now.
type Document struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Path is where the host publishes it.
	Path string `json:"path"`
	// Subject is who accepts it: SubjectUser or SubjectWorkspace.
	Subject string `json:"subject"`
	Version string `json:"version"`
	// Material is the oldest version an acceptance may be of and still count.
	Material string `json:"material"`
}

var defaultCatalog = []Document{
	{ID: Terms, Title: "Terms of Service", Path: "/legal/terms", Subject: SubjectUser},
	{ID: Privacy, Title: "Privacy Policy", Path: "/legal/privacy", Subject: SubjectUser},
	{ID: AcceptableUse, Title: "Acceptable Use Policy", Path: "/legal/acceptable-use", Subject: SubjectWorkspace},
	{ID: DPA, Title: "Data Processing Addendum", Path: "/legal/dpa", Subject: SubjectWorkspace},
}

var catalog struct {
	mu   sync.RWMutex
	docs []Document
}

// SetCatalog replaces the documents (a host's own set; nil restores the
// default). A document's Version and Material are its defaults; the
// environment still overrides them.
func SetCatalog(docs []Document) {
	catalog.mu.Lock()
	catalog.docs = append([]Document(nil), docs...)
	catalog.mu.Unlock()
}

// env reads IDENTITY_LEGAL_<ID>_<WHAT>, e.g. IDENTITY_LEGAL_TERMS_VERSION.
func env(id, what string) string {
	return strings.TrimSpace(os.Getenv("IDENTITY_LEGAL_" + strings.ToUpper(id) + "_" + what))
}

// Documents is the catalog with each document's current and material versions:
// IDENTITY_LEGAL_<ID>_VERSION and IDENTITY_LEGAL_<ID>_MATERIAL, else the
// catalog's. An unset version is FirstVersion; an unset material version is
// FirstVersion too (every acceptance counts), and one later than the current
// version is capped at it.
func Documents() []Document {
	catalog.mu.RLock()
	src := catalog.docs
	catalog.mu.RUnlock()
	if src == nil {
		src = defaultCatalog
	}
	out := make([]Document, len(src))
	for i, d := range src {
		if d.Subject == "" {
			d.Subject = SubjectUser
		}
		if v := env(d.ID, "VERSION"); v != "" {
			d.Version = v
		}
		if d.Version == "" {
			d.Version = FirstVersion
		}
		if v := env(d.ID, "MATERIAL"); v != "" {
			d.Material = v
		}
		if d.Material == "" {
			d.Material = FirstVersion
		}
		if d.Material > d.Version {
			d.Material = d.Version
		}
		out[i] = d
	}
	return out
}

// Get is one document.
func Get(id string) (Document, bool) {
	for _, d := range Documents() {
		if d.ID == id {
			return d, true
		}
	}
	return Document{}, false
}

// Current is a document's current version, "" for an unknown one.
func Current(id string) string {
	d, _ := Get(id)
	return d.Version
}

// For lists the ids of the documents subject accepts.
func For(subject string) []string {
	var out []string
	for _, d := range Documents() {
		if d.Subject == subject {
			out = append(out, d.ID)
		}
	}
	return out
}

// Record stores that by accepted version of doc for the subject, at where.
// Accepting the same version again keeps the first record.
func Record(ctx context.Context, db *gorm.DB, subjectType, subjectID, doc, version, by, where string, now time.Time) error {
	return db.WithContext(ctx).Exec(`INSERT INTO "IdentityLegalAcceptances"
		("id", "subject_type", "subject_id", "document", "version", "accepted_at", "accepted_by", "context")
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT ("subject_type", "subject_id", "document", "version") DO NOTHING`,
		uuid.NewString(), subjectType, subjectID, doc, version, now.UTC(), by, where).Error
}

// AcceptedAt is when the subject first accepted a version of doc that still
// counts (the material version or later), nil when none does.
func AcceptedAt(ctx context.Context, db *gorm.DB, subjectType, subjectID, doc string) (*time.Time, error) {
	d, ok := Get(doc)
	if !ok {
		return nil, nil
	}
	var at []time.Time
	err := db.WithContext(ctx).Raw(`SELECT "accepted_at" FROM "IdentityLegalAcceptances"
		WHERE "subject_type" = ? AND "subject_id" = ? AND "document" = ? AND "version" >= ?
		ORDER BY "accepted_at" LIMIT 1`, subjectType, subjectID, doc, d.Material).Scan(&at).Error
	if err != nil || len(at) == 0 {
		return nil, err
	}
	t := at[0].UTC()
	return &t, nil
}

// Ever reports whether the subject has accepted any version of any document, so
// a form can tell a first acceptance (an account someone else made) from a new version.
func Ever(ctx context.Context, db *gorm.DB, subjectType, subjectID string) (bool, error) {
	var n int64
	err := db.WithContext(ctx).Raw(`SELECT count(*) FROM "IdentityLegalAcceptances"
		WHERE "subject_type" = ? AND "subject_id" = ?`, subjectType, subjectID).Scan(&n).Error
	return n > 0, err
}

// Due is which of docs the subject has no acceptance of that still counts.
func Due(ctx context.Context, db *gorm.DB, subjectType, subjectID string, docs []string) ([]Document, error) {
	out := []Document{}
	for _, id := range docs {
		at, err := AcceptedAt(ctx, db, subjectType, subjectID, id)
		if err != nil {
			return nil, err
		}
		if at == nil {
			if d, ok := Get(id); ok {
				out = append(out, d)
			}
		}
	}
	return out, nil
}

// Matches reports whether versions names the current version of every doc: a
// form must have shown what is in force now.
func Matches(versions map[string]string, docs []string) bool {
	for _, id := range docs {
		if versions[id] == "" || versions[id] != Current(id) {
			return false
		}
	}
	return true
}
