package accounts

import (
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateLegacy(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "config.enc"), "cfg")
	write(t, filepath.Join(dir, "session.enc"), "sess")
	write(t, filepath.Join(dir, "session.enc.cache"), "cache")
	write(t, filepath.Join(dir, "session.enc.meta"), `{"id":1,"name":"Kyl","username":"kyl"}`)

	if !HasLegacySession(dir) {
		t.Fatal("legacy session should be detected")
	}
	if err := MigrateLegacy(dir, "Personal"); err != nil {
		t.Fatal(err)
	}

	for _, f := range []string{"session.enc", "session.enc.cache", "session.enc.meta"} {
		if fileExists(filepath.Join(dir, f)) {
			t.Errorf("%s should have left the config root", f)
		}
		if !fileExists(filepath.Join(dir, "profiles", "personal", f)) {
			t.Errorf("%s should be in profiles/personal", f)
		}
	}
	if !fileExists(filepath.Join(dir, "config.enc")) {
		t.Error("config.enc must stay in the config root")
	}
	if HasLegacySession(dir) {
		t.Error("legacy session should be gone")
	}
	if got := Active(dir); got != "personal" {
		t.Errorf("active = %q, want personal", got)
	}
	if a, ok := Get(dir, "personal"); !ok || a.Meta.Username != "kyl" {
		t.Errorf("profile not readable after migration: %+v %v", a, ok)
	}
}

func TestMigrateLegacyErrors(t *testing.T) {
	dir := t.TempDir()
	if err := MigrateLegacy(dir, "work"); err == nil {
		t.Error("expected error when there is nothing to migrate")
	}

	write(t, filepath.Join(dir, "session.enc"), "old")
	write(t, SessionPath(dir, "taken"), "other")

	for _, bad := range []string{"", "default", "bad name", "../x"} {
		if err := MigrateLegacy(dir, bad); err == nil {
			t.Errorf("name %q should be rejected", bad)
		}
	}
	if err := MigrateLegacy(dir, "taken"); err == nil {
		t.Error("existing profile name should be rejected")
	}
	if !HasLegacySession(dir) {
		t.Error("a failed migration must leave the old session untouched")
	}
}

func TestMigrateLegacyKeepsOtherActive(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "session.enc"), "old")
	write(t, SessionPath(dir, "work"), "w")
	if err := SetActive(dir, "work"); err != nil {
		t.Fatal(err)
	}
	if err := MigrateLegacy(dir, "personal"); err != nil {
		t.Fatal(err)
	}
	if got := Active(dir); got != "work" {
		t.Errorf("active = %q, want work (unchanged)", got)
	}
}
