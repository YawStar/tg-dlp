// Package accounts keeps track of the saved Telegram accounts (sessions).
//
// Layout inside the config folder (~/.tg-dlp):
//
//	session.enc                    the "default" account
//	session.enc.meta               its display name (not secret)
//	profiles/<name>/session.enc    every other account
//	profiles/<name>/session.enc.meta
//	active                         name of the account that commands use
//
// Only the display name / username are stored in the ".meta" files so the
// account list can show real names like Telegram Desktop does. They contain
// no keys: the session itself stays encrypted.
package accounts

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// ValidName reports whether name is a usable profile name.
func ValidName(name string) bool { return nameRe.MatchString(name) }

// Meta is the display information of an account.
type Meta struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Username string `json:"username"`
}

// MetaPath returns the ".meta" file that belongs to a session file.
func MetaPath(sessionPath string) string { return sessionPath + ".meta" }

// LoadMeta reads the display information of a session (ok=false if unknown).
func LoadMeta(sessionPath string) (Meta, bool) {
	data, err := os.ReadFile(MetaPath(sessionPath))
	if err != nil {
		return Meta{}, false
	}
	var m Meta
	if json.Unmarshal(data, &m) != nil {
		return Meta{}, false
	}
	return m, true
}

// SaveMeta stores the display information (only writes when it changed).
func SaveMeta(sessionPath string, m Meta) error {
	if old, ok := LoadMeta(sessionPath); ok && old == m {
		return nil
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tmp := MetaPath(sessionPath) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, MetaPath(sessionPath))
}

// SessionPath returns the session file of a profile ("" = default account).
func SessionPath(configDir, profile string) string {
	if profile == "" {
		return filepath.Join(configDir, "session.enc")
	}
	return filepath.Join(configDir, "profiles", profile, "session.enc")
}

// Account is one saved session.
type Account struct {
	Profile     string // "" = default
	SessionPath string
	Meta        Meta
	HasMeta     bool
}

// ProfileName is the profile name as shown to the user.
func (a Account) ProfileName() string {
	if a.Profile == "" {
		return "default"
	}
	return a.Profile
}

// Label is the human readable name: "Kyl (@kyl)".
func (a Account) Label() string {
	if !a.HasMeta || (a.Meta.Name == "" && a.Meta.Username == "") {
		return "(name not known yet)"
	}
	label := a.Meta.Name
	if a.Meta.Username != "" {
		if label != "" {
			label += " "
		}
		label += "(@" + a.Meta.Username + ")"
	}
	return label
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func build(profile, sessionPath string) Account {
	m, ok := LoadMeta(sessionPath)
	return Account{Profile: profile, SessionPath: sessionPath, Meta: m, HasMeta: ok}
}

// List returns all saved accounts: default first, then the others by name.
func List(configDir string) []Account {
	var list []Account
	if p := SessionPath(configDir, ""); fileExists(p) {
		list = append(list, build("", p))
	}
	var names []string
	if entries, err := os.ReadDir(filepath.Join(configDir, "profiles")); err == nil {
		for _, e := range entries {
			if e.IsDir() && fileExists(SessionPath(configDir, e.Name())) {
				names = append(names, e.Name())
			}
		}
	}
	sort.Strings(names)
	for _, n := range names {
		list = append(list, build(n, SessionPath(configDir, n)))
	}
	return list
}

// Get returns the account of a profile (ok=false if it has no session).
func Get(configDir, profile string) (Account, bool) {
	p := SessionPath(configDir, profile)
	if !fileExists(p) {
		return Account{}, false
	}
	return build(profile, p), true
}

// Find looks an account up by profile name, @username or display name.
func Find(list []Account, query string) (Account, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	qUser := strings.TrimPrefix(q, "@")
	if q == "default" {
		q = ""
	}
	var hits []Account
	for _, a := range list {
		switch {
		case strings.ToLower(a.Profile) == q && (q != "" || a.Profile == ""):
			return a, nil // exact profile name wins
		case a.HasMeta && q != "" && (strings.ToLower(a.Meta.Username) == qUser ||
			strings.ToLower(strings.TrimSpace(a.Meta.Name)) == q):
			hits = append(hits, a)
		}
	}
	switch len(hits) {
	case 0:
		return Account{}, fmt.Errorf("no account matches %q (run: tg-dlp accounts)", query)
	case 1:
		return hits[0], nil
	}
	return Account{}, fmt.Errorf("%q matches several accounts - use the profile name", query)
}

func activeFile(configDir string) string { return filepath.Join(configDir, "active") }

// Active returns the profile that commands use when no --profile is given
// ("" = default account).
func Active(configDir string) string {
	data, err := os.ReadFile(activeFile(configDir))
	if err != nil {
		return ""
	}
	name := strings.ToLower(strings.TrimSpace(string(data)))
	if name == "default" || !ValidName(name) {
		return ""
	}
	return name
}

// SetActive makes profile the active account ("" = default).
func SetActive(configDir, profile string) error {
	if profile == "" {
		if err := os.Remove(activeFile(configDir)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return os.WriteFile(activeFile(configDir), []byte(profile+"\n"), 0o600)
}

// Rename gives an account a new profile name ("" or "default" = the default
// slot). The session file, the saved display name and the password cache are
// moved together, and the active account follows the rename. If anything
// fails, the files that were already moved are put back.
func Rename(configDir, from, to string) error {
	if to == "default" {
		to = ""
	}
	if to != "" && !ValidName(to) {
		return fmt.Errorf("invalid name %q (use letters, digits, '-' and '_', max 32 characters)", to)
	}
	if from == to {
		return errors.New("the account already has that name")
	}

	src, dst := SessionPath(configDir, from), SessionPath(configDir, to)
	if !fileExists(src) {
		return errors.New("that account does not exist")
	}
	if fileExists(dst) {
		return fmt.Errorf("an account with that name already exists")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}

	var moved []string
	for _, suffix := range []string{"", ".meta", ".cache"} {
		if _, err := os.Stat(src + suffix); err != nil {
			continue // e.g. no password cache
		}
		if err := os.Rename(src+suffix, dst+suffix); err != nil {
			for _, m := range moved {
				_ = os.Rename(dst+m, src+m)
			}
			if to != "" {
				_ = os.Remove(filepath.Dir(dst))
			}
			return fmt.Errorf("cannot move %s: %w", filepath.Base(src+suffix), err)
		}
		moved = append(moved, suffix)
	}

	if from != "" {
		_ = os.Remove(filepath.Dir(src)) // only succeeds when the folder is empty
	}
	if Active(configDir) == from {
		return SetActive(configDir, to)
	}
	return nil
}

// HasLegacySession reports whether an old single-account session
// (<configDir>/session.enc, the layout before "profiles/") is still there.
func HasLegacySession(configDir string) bool {
	return fileExists(SessionPath(configDir, ""))
}

// MigrateLegacy moves the old single-account session into profiles/<name>/.
//
// session.enc, session.enc.meta and the password cache (session.enc.cache) are
// moved together. config.enc (shared API credentials) is left where it is. If
// the old session was the active account, the new profile becomes active.
func MigrateLegacy(configDir, name string) error {
	name = strings.ToLower(strings.TrimSpace(name))
	switch {
	case name == "default":
		return errors.New("'default' is reserved - choose another name")
	case !ValidName(name):
		return fmt.Errorf("invalid name %q (use letters, digits, '-' and '_', max 32 characters)", name)
	case !HasLegacySession(configDir):
		return errors.New("no old session found to migrate")
	}
	return Rename(configDir, "", name)
}
