package cmd

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"tg-dlp/core/accounts"
)

// maxMigrateTries is how many times a wrong profile name is asked again.
const maxMigrateTries = 3

// RunMigrateLegacy upgrades the session of an older tg-dlp version.
//
// Older versions kept a single session directly in the config folder:
//
//	~/.tg-dlp/session.enc
//	~/.tg-dlp/session.enc.cache
//
// The multi-account layout keeps every account in its own profile folder:
//
//	~/.tg-dlp/profiles/<name>/session.enc
//
// When the old files are found, the user is asked for a profile name (like
// "accounts" -> add) and the files are moved into that profile.
//
// It never blocks the command: if the user cancels, or the terminal is not
// interactive, the old session keeps working as the default account and the
// question is asked again on the next run.
func RunMigrateLegacy(configDir string) {
	if !accounts.HasLegacySession(configDir) {
		return
	}

	old, _ := accounts.Get(configDir, "")

	fmt.Println("\n📦 Session Data Migration")
	fmt.Printf("   Found a session from an older tg-dlp version: %s\n", old.Label())
	fmt.Println("   It will be moved into the new multi-account folder (profiles/).")

	if !isInteractive() {
		fmt.Println("⚠️  Not an interactive terminal - migration skipped.")
		fmt.Println("   Run tg-dlp in a terminal once to give this account a profile name.")
		return
	}

	in := bufio.NewReader(os.Stdin)
	for try := 0; try < maxMigrateTries; try++ {
		name := strings.ToLower(promptLine(in, "\n   Name for this account (letters/digits, e.g. personal) [Enter = skip]: "))
		if name == "" {
			fmt.Println("⏭  Skipped - the old session still works. You will be asked again next time.")
			return
		}
		if err := accounts.MigrateLegacy(configDir, name); err != nil {
			fmt.Printf("❌ %v\n", err)
			continue
		}
		if a, ok := accounts.Get(configDir, name); ok {
			fmt.Printf("\n✅ Migrated %s -> [profile: %s]\n", a.Label(), a.ProfileName())
		} else {
			fmt.Printf("\n✅ Migrated -> [profile: %s]\n", name)
		}
		return
	}
	fmt.Println("⏭  Migration not finished - the old session still works. You will be asked again next time.")
}
