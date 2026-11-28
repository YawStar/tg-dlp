package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"tg-dlp/core/session"
)

const minSessionPasswordLen = 4

// RunSetSessionPasswordCmd implements "config-session-password <password>".
//
//   - No session yet: the password is stored and the first "tg-dlp login"
//     uses it (no "new password / confirm" prompts).
//   - Session exists: the session file is re-encrypted with the new password
//     (the current password is asked for once, unless it is still cached).
func RunSetSessionPasswordCmd(args []string, sessionPath string) error {
	if len(args) != 1 {
		return errors.New("usage: tg-dlp config-session-password <new-password>")
	}
	newPass := args[0]
	if len(newPass) < minSessionPasswordLen {
		return fmt.Errorf("password must be at least %d characters", minSessionPasswordLen)
	}
	if err := os.MkdirAll(filepath.Dir(sessionPath), 0o700); err != nil {
		return err
	}

	// ---- first time: nothing to encrypt yet --------------------------------
	if !fileExists(sessionPath) {
		if err := session.SavePendingPassword(sessionPath, newPass); err != nil {
			return fmt.Errorf("cannot save the password: %w", err)
		}
		fmt.Println("✅ Session password set.")
		fmt.Println("   It will be used when you log in:  tg-dlp login --qr")
		return nil
	}

	// ---- session exists: change its password -------------------------------
	ctx := context.Background()
	var data []byte

	if cached, ok := session.LoadPasswordFromCache(sessionPath); ok {
		st := &session.EncryptedSessionStorage{Path: sessionPath, Password: cached}
		if d, err := st.LoadSession(ctx); err == nil {
			data = d
		}
	}
	for attempt := 1; data == nil && attempt <= 3; attempt++ {
		old := session.PromptPassword("🔑 Enter CURRENT session password: ")
		st := &session.EncryptedSessionStorage{Path: sessionPath, Password: old}
		d, err := st.LoadSession(ctx)
		if err == nil {
			data = d
			break
		}
		fmt.Printf("❌ Incorrect password (%d/3).\n", attempt)
	}
	if data == nil {
		return errors.New("invalid password")
	}

	newStorage := &session.EncryptedSessionStorage{Path: sessionPath, Password: newPass}
	if err := newStorage.StoreSession(ctx, data); err != nil {
		return fmt.Errorf("cannot re-encrypt the session: %w", err)
	}

	// The cached copy holds the OLD password.
	session.ClearPasswordCache(sessionPath)
	session.ClearPendingPassword(sessionPath)
	fmt.Println("✅ Session password changed.")
	fmt.Println("   The next command will ask for it; to remember it run: tg-dlp config-cache <0-5>")
	return nil
}
