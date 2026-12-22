package tests

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/awesome-goose/goose/io/output"
	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
	"github.com/thescaffold/gox-apps/libs/identity/app/user"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/export"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
)

func (r *rig) requestExport(u *user.User, ws string, d auth.RequestExportDto) reply {
	r.t.Helper()
	d.Ctx = signedIn(u.Id, ws)
	return decode(r.t, r.ctl.RequestExport(&d))
}

// download opens the link and returns what the host's builder streamed, or the
// error reply.
func (r *rig) download(token string) (string, *reply) {
	r.t.Helper()
	out := r.ctl.DownloadExport(&auth.DownloadExportDto{Ctx: ntxctx.NTXContext{IP: testIP()}, Token: token})
	s, ok := out.(*output.StreamingOutput)
	if !ok {
		rep := decode(r.t, out)
		return "", &rep
	}
	var buf bytes.Buffer
	if err := s.StreamContextCallback()(context.Background(), func(b []byte) error { buf.Write(b); return nil }); err != nil {
		r.t.Fatal(err)
	}
	return buf.String(), nil
}

func withBuilder(t *testing.T) {
	export.SetBuilder(func(ctx context.Context, userID string, w io.Writer) error {
		_, err := io.WriteString(w, "archive of "+userID)
		return err
	})
	t.Cleanup(func() { export.SetBuilder(nil) })
}

func TestExport_ALinkWorksOnceAndIsInTheHistory(t *testing.T) {
	withBuilder(t)
	r := newRig(t)
	u, ws := r.person("export")
	rep := r.requestExport(u, ws, auth.RequestExportDto{})
	token, _ := rep.data()["token"].(string)
	if rep.code != 200 || token == "" || rep.data()["url"] == nil {
		t.Fatalf("request: HTTP %d %v", rep.code, rep.body)
	}
	got, bad := r.download(token)
	if bad != nil || got != "archive of "+u.Id {
		t.Fatalf("download: %q %+v", got, bad)
	}
	if _, bad := r.download(token); bad == nil || bad.code != 410 || codeOf(*bad) != "export_gone" {
		t.Fatalf("second download: %+v, want 410 export_gone", bad)
	}
	hist := decode(t, r.ctl.Exports(&auth.ExportsDto{Ctx: signedIn(u.Id, ws)}))
	if len(hist.list()) != 1 || hist.list()[0].(map[string]any)["downloadedAt"] == nil {
		t.Fatalf("history: %v", hist.body)
	}
}

func TestExport_UnavailableWithoutABuilder(t *testing.T) {
	r := newRig(t)
	u, ws := r.person("nobuilder")
	if rep := r.requestExport(u, ws, auth.RequestExportDto{}); rep.code != 503 {
		t.Fatalf("no builder: HTTP %d, want 503", rep.code)
	}
}

func TestExport_ExpiredOrClosedExportsNothing(t *testing.T) {
	withBuilder(t)
	r := newRig(t)
	u, ws := r.person("expired")
	tok, _, err := export.Create(context.Background(), r.db, u.Id, "", time.Now().Add(-25*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, bad := r.download(tok); bad == nil || bad.code != 410 {
		t.Fatalf("expired link: %+v, want 410", bad)
	}
	tok = r.requestExport(u, ws, auth.RequestExportDto{}).data()["token"].(string)
	r.closeAccount(u, ws)
	if _, bad := r.download(tok); bad == nil || bad.code != 410 {
		t.Fatalf("closed account: %+v, want 410", bad)
	}
}

func TestExport_APersonWithASecondFactorProvesItFirst(t *testing.T) {
	withBuilder(t)
	m := newMfaRig(t)
	u, ws := m.person("export2fa")
	secret, _ := m.enroll(u, ws)
	if rep := m.requestExport(u, ws, auth.RequestExportDto{}); rep.code == 200 {
		t.Fatalf("no proof: HTTP %d, want a refusal", rep.code)
	}
	ch := decode(t, m.ctl.MfaStepUp(&auth.MfaDto{Ctx: ctxOf(u, ws)}))
	challenge, _ := ch.data()["challenge"].(string)
	rep := m.requestExport(u, ws, auth.RequestExportDto{Challenge: challenge, Code: m.code(secret)})
	if rep.code != 200 {
		t.Fatalf("with proof: HTTP %d %v", rep.code, rep.body)
	}
}
