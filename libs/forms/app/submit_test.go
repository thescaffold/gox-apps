package app

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/awesome-goose/goose/modules/sql"
	formpkg "github.com/thescaffold/gox-apps/libs/forms/app/form"
	formfieldpkg "github.com/thescaffold/gox-apps/libs/forms/app/formfield"
	formlogpkg "github.com/thescaffold/gox-apps/libs/forms/app/formlog"
	"github.com/thescaffold/gox-apps/libs/forms/pkg/submission"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// A stored submission reaches the hosts' hooks with its form, workspace,
// values and submitter; a failing hook is reported as a HookError.
func TestSaveFormRunsSubmissionHooks(t *testing.T) {
	dsn := os.Getenv("FORMS_TEST_DB_URL")
	if dsn == "" {
		t.Skip("FORMS_TEST_DB_URL not set; skipping integration test")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	q := (&sql.Query{}).With(&sql.Db{DB: db})
	for _, m := range AllMigrations {
		if err := m.Run(q); err != nil {
			t.Fatalf("migration %T: %v", m, err)
		}
	}
	forms := &formpkg.FormEntity{Entity: (&sql.Entity[formpkg.Form]{}).With(q)}
	forms.OnRegister()
	fields := &formfieldpkg.FormFieldEntity{Entity: (&sql.Entity[formfieldpkg.FormField]{}).With(q)}
	fields.OnRegister()
	logs := &formlogpkg.FormLogEntity{Entity: (&sql.Entity[formlogpkg.FormLog]{}).With(q)}
	logs.OnRegister()
	svc := &AppService{formEntity: forms, formFieldEntity: fields, formLogEntity: logs}

	form := &formpkg.Form{UserId: "u", ClientId: "c", WorkspaceId: "ws-hook", TypeId: "t", Key: "hook-k", Name: "hook-form"}
	if err := forms.Insert(form); err != nil {
		t.Fatal(err)
	}
	if err := fields.Insert(&formfieldpkg.FormField{FormId: form.Id, Key: "email", Name: "Email", Type: "text"}); err != nil {
		t.Fatal(err)
	}

	var got []submission.Submission
	fail := false
	remove := submission.OnSubmit(func(_ context.Context, s submission.Submission) error {
		got = append(got, s)
		if fail {
			return errors.New("intake down")
		}
		return nil
	})
	defer remove()

	by := Submitter{IP: "203.0.113.9"}
	if err := svc.SaveFormFrom(context.Background(), form.Id, map[string]any{"email": "ada@example.com"}, by); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("hook ran %d times, want 1", len(got))
	}
	s := got[0]
	if s.FormID != form.Id || s.WorkspaceID != "ws-hook" || s.Values["email"] != "ada@example.com" || s.IP != by.IP || len(s.LogIDs) != 1 || s.LogIDs[0] == "" || s.At.IsZero() {
		t.Fatalf("submission = %+v", s)
	}

	// An unknown field is refused before anything is stored or any hook runs.
	if err := svc.SaveFormFrom(context.Background(), form.Id, map[string]any{"nope": 1}, by); err == nil || len(got) != 1 {
		t.Fatalf("unknown field: err %v, hook ran %d times", err, len(got))
	}

	fail = true
	err = svc.SaveFormFrom(context.Background(), form.Id, map[string]any{"email": "b@example.com"}, by)
	var hookErr *HookError
	if !errors.As(err, &hookErr) {
		t.Fatalf("failing hook: err = %v, want HookError", err)
	}
	if n, _ := logs.Count(`form_id = ? AND value = ?`, form.Id, "b@example.com"); n != 1 {
		t.Fatalf("a failing hook left %d stored rows, want 1 (the submission is kept)", n)
	}
}
