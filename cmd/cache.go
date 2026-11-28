package cmd

import (
	"context"
	"fmt"
	"strings"
	"time"

	"tg-dlp/core/session"
)

const unexpiredCache = 100 * 365 * 24 * time.Hour

// cacheDurationFromChoice maps a menu number to a duration.
// ok is false for an unknown choice.
func cacheDurationFromChoice(choice string) (d time.Duration, ok bool) {
	switch choice {
	case "1", "":
		return 30 * time.Minute, true
	case "2":
		return 1 * time.Hour, true
	case "3":
		return 2 * time.Hour, true
	case "4":
		return 3 * time.Hour, true
	case "5":
		return 0, true // once: do not cache
	case "0":
		return unexpiredCache, true
	}
	return 0, false
}

// RunSetCacheCmd implements "set-cache" / "config-cache".
//
//	tg-dlp config-cache        -> shows the menu
//	tg-dlp config-cache 0      -> same as picking option 0 in the menu
func RunSetCacheCmd(args []string, sessionPath string) error {
	if !fileExists(sessionPath) {
		return fmt.Errorf("no session yet - log in first (tg-dlp login --qr)")
	}

	var duration time.Duration
	if len(args) > 0 {
		choice := strings.TrimSpace(args[0])
		d, ok := cacheDurationFromChoice(choice)
		if !ok || choice == "" {
			return fmt.Errorf("invalid option %q - use 0 (until session expires), 1 (30m), 2 (1h), 3 (2h), 4 (3h) or 5 (don't cache)", args[0])
		}
		duration = d
	} else {
		fmt.Println("\n⏱  How long should I remember the session password?")
		fmt.Println("   1. 30 mins (Default)")
		fmt.Println("   2. 1 hour")
		fmt.Println("   3. 2 hours")
		fmt.Println("   4. 3 hours")
		fmt.Println("   5. Once (Do not cache)")
		fmt.Println("   0. Until session expires (Unexpired)")
		fmt.Print("\n👉 Choose an option: ")

		var choice string
		_, _ = fmt.Scanln(&choice)
		d, ok := cacheDurationFromChoice(choice)
		if !ok {
			fmt.Println("⚠ Invalid choice. Using default (30 mins).")
			d = 30 * time.Minute
		}
		duration = d
	}

	if duration == 0 {
		session.ClearPasswordCache(sessionPath)
		fmt.Println("✅ Password will not be cached.")
		return nil
	}

	// Reuse the cached password when it is still valid, otherwise ask for it.
	password := ""
	if cached, found := session.LoadPasswordFromCache(sessionPath); found {
		st := &session.EncryptedSessionStorage{Path: sessionPath, Password: cached}
		if _, err := st.LoadSession(context.Background()); err == nil {
			password = cached
		}
	}
	if password == "" {
		password = session.PromptPassword("🔑 Enter session password to apply new cache setting: ")
		st := &session.EncryptedSessionStorage{Path: sessionPath, Password: password}
		if _, err := st.LoadSession(context.Background()); err != nil {
			return fmt.Errorf("invalid password")
		}
	}

	session.SavePasswordToCache(sessionPath, password, duration)
	if duration == unexpiredCache {
		fmt.Println("✅ Password will be remembered until the session file is deleted.")
	} else {
		fmt.Printf("✅ Password will be remembered for %v.\n", duration)
	}
	return nil
}
