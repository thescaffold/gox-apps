package log

import (
	"encoding/json"
	"time"

	"github.com/awesome-goose/goose/modules/sql"
	"github.com/thescaffold/gox-apps/libs/notification/pkg/secrets"
	"gorm.io/gorm"
)

type Log struct {
	sql.BaseEntity

	Reference   string          `gorm:"column:reference;type:varchar(255);not null"  json:"reference"`
	UserId      *string         `gorm:"column:user_id;type:varchar(36)"              json:"userId,omitempty"`
	ClientId    *string         `gorm:"column:client_id;type:varchar(255)"           json:"clientId,omitempty"`
	WorkspaceId *string         `gorm:"column:workspace_id;type:varchar(36)"         json:"workspaceId,omitempty"`
	Key         string          `gorm:"column:key;type:varchar(255);not null"        json:"key"`
	Subject     string          `gorm:"column:subject;type:varchar(255);not null"    json:"subject"`
	Channels    json.RawMessage `gorm:"column:channels;type:jsonb;not null"          json:"channels"`
	Data        json.RawMessage `gorm:"column:data;type:jsonb"                       json:"data,omitempty"`
	Message     json.RawMessage `gorm:"column:message;type:jsonb"                    json:"message,omitempty"`
	Meta        json.RawMessage `gorm:"column:meta;type:jsonb"                       json:"meta,omitempty"`
	ReadAt      *time.Time      `gorm:"column:read_at;type:timestamp"                json:"readAt,omitempty"`
	PublishAt   *time.Time      `gorm:"column:publish_at;type:timestamp"             json:"publishAt,omitempty"`
	ExpireAt    *time.Time      `gorm:"column:expire_at;type:timestamp"              json:"expireAt,omitempty"`
	Type        *string         `gorm:"column:type;type:varchar(255)"                json:"type,omitempty"`
	Priority    *string         `gorm:"column:priority;type:varchar(255)"            json:"priority,omitempty"`
	Theme       *string         `gorm:"column:theme;type:varchar(255)"               json:"theme,omitempty"`
	Scope       *string         `gorm:"column:scope;type:varchar(255)"               json:"scope,omitempty"`
	Position    *string         `gorm:"column:position;type:varchar(255)"            json:"position,omitempty"`
	Status      *string         `gorm:"column:status;type:varchar(255)"              json:"status,omitempty"`
	TemplateId  *string         `gorm:"column:template_id;type:varchar(36)"          json:"templateId,omitempty"`
	RuleId      *string         `gorm:"column:rule_id;type:varchar(36)"              json:"ruleId,omitempty"`

	// Sealed holds, encrypted, the data as the caller gave it, secrets and all,
	// until the message is delivered (then it is emptied); Data holds it
	// redacted from the start (D-130). Never serialized.
	Sealed *string `gorm:"column:sealed;type:text" json:"-"`
	// Secret names the data fields the caller marks secret, besides those
	// whose names say so (secrets.IsSecretName). Not a column.
	Secret []string `gorm:"-" json:"secret,omitempty"`
}

// BeforeCreate redacts the row's data before it is written, and seals the
// original for the provider (D-130). Every insert goes through it, whichever
// path made the row.
func (l *Log) BeforeCreate(tx *gorm.DB) error {
	if err := l.BaseEntity.BeforeCreate(tx); err != nil {
		return err
	}
	return l.Seal()
}

// Seal replaces Data by its redacted form and keeps the original sealed in
// Sealed, when there is anything to redact. Calling it again does nothing.
func (l *Log) Seal() error {
	if len(l.Data) == 0 || (l.Sealed != nil && *l.Sealed != "") {
		return nil
	}
	red, changed := secrets.Redact(l.Data, l.Secret)
	if !changed {
		return nil
	}
	sealed, err := secrets.Seal(l.Data, l.Reference)
	if err != nil {
		return err
	}
	l.Data, l.Sealed = red, &sealed
	return nil
}

// Opened is the data to send the message with: the sealed original when there
// is one, else Data. An error means the original could not be opened (another
// key); Data, redacted, comes back with it.
func (l *Log) Opened() (json.RawMessage, error) {
	if l.Sealed == nil || *l.Sealed == "" {
		return l.Data, nil
	}
	plain, err := secrets.Open(*l.Sealed, l.Reference)
	if err != nil {
		return l.Data, err
	}
	return plain, nil
}

// Public is the data as it may be stored and shown: Data with every secret
// redacted (already so for a row that was written; this covers one that was
// not).
func (l *Log) Public() json.RawMessage {
	red, _ := secrets.Redact(l.Data, l.Secret)
	return red
}

func (Log) TableName() string { return "NotificationLogs" }

type LogEntity struct {
	*sql.Entity[Log] `inject:""`
}

func (e *LogEntity) OnRegister() {
	e.Hydrate("NotificationLogs", []string{"reference", "user_id", "workspace_id", "key"}, nil, nil, nil, nil, nil, "created_at desc")
}
