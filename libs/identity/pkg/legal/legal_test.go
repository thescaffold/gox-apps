package legal

import "testing"

func TestVersionsComeFromTheEnvironmentAndMaterialIsCapped(t *testing.T) {
	t.Setenv("IDENTITY_LEGAL_TERMS_VERSION", "2027-01-01")
	t.Setenv("IDENTITY_LEGAL_TERMS_MATERIAL", "2028-01-01")
	d, ok := Get(Terms)
	if !ok || d.Version != "2027-01-01" || d.Material != "2027-01-01" {
		t.Fatalf("terms = %+v", d)
	}
	p, _ := Get(Privacy)
	if p.Version != FirstVersion || p.Material != FirstVersion {
		t.Fatalf("privacy = %+v", p)
	}
}

func TestSubjectsAndMatches(t *testing.T) {
	if got := For(SubjectUser); len(got) != 2 || got[0] != Terms || got[1] != Privacy {
		t.Fatalf("person's documents = %v", got)
	}
	if got := For(SubjectWorkspace); len(got) != 2 {
		t.Fatalf("workspace's documents = %v", got)
	}
	if !Matches(map[string]string{Terms: FirstVersion, Privacy: FirstVersion}, For(SubjectUser)) {
		t.Fatal("current versions do not match")
	}
	if Matches(map[string]string{Terms: FirstVersion}, For(SubjectUser)) {
		t.Fatal("a missing document matches")
	}
}

func TestAHostsOwnCatalog(t *testing.T) {
	SetCatalog([]Document{{ID: "learner_code", Title: "Learner code of conduct", Path: "/legal/code", Version: "2026-12-01"}})
	t.Cleanup(func() { SetCatalog(nil) })
	if got := For(SubjectUser); len(got) != 1 || got[0] != "learner_code" {
		t.Fatalf("documents = %v", got)
	}
	if Current("learner_code") != "2026-12-01" || Current(Terms) != "" {
		t.Fatal("the catalog was not replaced")
	}
}
