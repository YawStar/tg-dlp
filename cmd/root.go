package cmd

import (
	"bufio"
	"context"
	"embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"tg-dlp/core/accounts"
	"tg-dlp/core/session"
	"tg-dlp/pkg/runtime"
)

// Embedded default API credentials ("<api_id>|<api_hash>").
//
// The pattern matches the committed placeholder secret.txt.example, so the
// project still BUILDS when the real (git-ignored) secret.txt is missing -
// with a plain "//go:embed secret.txt" every clone/CI build without that
// file fails with "no matching files found".
//
//go:embed secret.tx*
var secretFS embed.FS

func embeddedCredentials() string {
	data, err := secretFS.ReadFile("secret.txt")
	if err != nil {
		return ""
	}
	return string(data)
}

// Default API credentials (replace with your own).
const (
	DefaultAPIID   = 0
	DefaultAPIHash = ""
)

var exitCode int

// reportError prints err and remembers that the process must exit non-zero.
func reportError(err error) {
	if errors.Is(err, context.Canceled) {
		fmt.Println("\n🛑 Interrupted. Partial downloads are kept; run the same command again to resume.")
		exitCode = 130
		return
	}
	fmt.Printf("Error: %v\n", err)
	exitCode = 1
}

// profileRe: lower-case letters, digits, "-" and "_" (also keeps names safe as folder names).
var profileRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// extractProfile removes --profile / -P (also "--profile=name") from args and
// returns the remaining arguments. Doing it here means every command keeps
// parsing its own flags exactly as before (-p is already "--path" in "up").
func extractProfile(args []string) (rest []string, profile string, err error) {
	if len(args) == 0 {
		return args, "", nil
	}
	rest = append(rest, args[0])
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--profile" || a == "-profile" || a == "-P":
			if i+1 >= len(args) {
				return nil, "", errors.New("--profile needs a name, e.g. --profile work")
			}
			profile = args[i+1]
			i++
		case strings.HasPrefix(a, "--profile="):
			profile = strings.TrimPrefix(a, "--profile=")
		case strings.HasPrefix(a, "-profile="):
			profile = strings.TrimPrefix(a, "-profile=")
		case strings.HasPrefix(a, "-P="):
			profile = strings.TrimPrefix(a, "-P=")
		default:
			rest = append(rest, a)
		}
	}
	return rest, profile, nil
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

// skipsMigration reports whether the command never touches a session, so the
// migration question would only be noise (help, version, update).
func skipsMigration(args []string) bool {
	if len(args) < 2 {
		return false // plain "tg-dlp": still migrate, then show the help
	}
	for _, a := range args[1:] {
		switch a {
		case "--update", "-U", "update", "-h", "--help", "-v", "--version":
			return true
		}
	}
	switch strings.ToLower(args[1]) {
	case "help", "version":
		return true
	}
	return false
}

// Run is the main dispatch. Call from main().
func Run() {
	defer func() {
		if exitCode != 0 {
			os.Exit(exitCode)
		}
	}()

	// Global Debug Check
	for _, arg := range os.Args {
		if arg == "--debug" || arg == "-debug" || arg == "--verbose" || arg == "-verbose" {
			runtime.DebugMode = true
			fmt.Println("🐛 Debug mode enabled")
			break
		}
	}

	runtime.CleanupOldBinary()

	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Println("❌ Cannot find user home directory:", err)
		return
	}
	configDir := filepath.Join(home, ".tg-dlp")
	os.MkdirAll(configDir, 0700)

	configPath := filepath.Join(configDir, "config.enc")

	// ---- account profiles -------------------------------------------------
	// No profile  -> ~/.tg-dlp/session.enc            (the original single session)
	// --profile x -> ~/.tg-dlp/profiles/x/session.enc (one session per account)
	// Each session has its own password and password cache. The API ID/hash
	// (config.enc) is shared by all profiles.
	args, profile, perr := extractProfile(os.Args)
	if perr != nil {
		reportError(perr)
		return
	}

	// ---- session data migration -------------------------------------------
	// An old ~/.tg-dlp/session.enc (single-account layout) is moved into
	// profiles/<name>/ before the account is chosen below, so the new active
	// profile is picked up straight away.
	if !skipsMigration(args) {
		RunMigrateLegacy(configDir)
	}
	if profile == "" {
		profile = os.Getenv("TG_DLP_PROFILE")
	}
	// Account selection, strongest first:
	//   --profile x   >   TG_DLP_PROFILE   >   the account chosen with "tg-dlp switch"   >   default
	explicit := strings.TrimSpace(profile) != ""
	if !explicit {
		profile = accounts.Active(configDir)
	}
	profile = strings.ToLower(strings.TrimSpace(profile))
	if profile == "default" {
		profile = ""
	}
	if profile != "" && !profileRe.MatchString(profile) {
		reportError(fmt.Errorf("invalid profile name %q (use letters, digits, '-' and '_', max 32 characters)", profile))
		return
	}
	os.Args = args // commands below never see the profile flag

	sessionPath := accounts.SessionPath(configDir, profile)
	if !explicit && profile != "" && !fileExists(sessionPath) {
		fmt.Printf("⚠️  The selected account %q no longer exists - using the default account.\n", profile)
		profile = ""
		sessionPath = accounts.SessionPath(configDir, "")
	}

	if len(os.Args) < 2 {
		PrintHelp()
		return
	}

	// ⭐ --update ဒါမှမဟုတ် -U ပါရင် Update စစ်ပြီး ထွက်သွားမယ် ⭐
	for _, arg := range os.Args[1:] {
		if arg == "--update" || arg == "-U" || arg == "update" {
			runtime.CheckForUpdates()
			return
		}
	}

	command := strings.ToLower(os.Args[1])

	switch command {
	case "help", "-h", "--help", "version", "-v", "--version",
		"accounts", "profiles", "view-accounts", "view-available-accounts", "view-available-profiles",
		"switch", "use", "rename", "config-session-password", "set-session-password":
		// no session involved
	default:
		// With several accounts always say which one is used, so nothing
		// is ever downloaded/deleted with the wrong account by mistake.
		if command == "login" && !explicit {
			// "login" asks for the profile name itself (see RunLoginNewProfileCmd).
		} else if all := accounts.List(configDir); len(all) > 1 || profile != "" {
			label := "(new account)"
			name := profile
			if name == "" {
				name = "default"
			}
			if a, ok := accounts.Get(configDir, profile); ok {
				label = a.Label()
			}
			fmt.Printf("👤 Account: %s [profile: %s]\n", label, name)
		}
	}

	switch command {
	case "accounts", "profiles", "view-accounts", "view-available-accounts", "view-available-profiles":
		if err := RunAccountsCmd(configDir, profile, os.Args[2:], func() (int, string) { return loadConfig(configPath) }); err != nil {
			reportError(err)
		}
		return
	case "rename":
		if err := RunRenameCmd(configDir, os.Args[2:]); err != nil {
			reportError(err)
		}
		return
	case "switch", "use":
		if err := RunSwitchCmd(configDir, profile, os.Args[2:], func() (int, string) { return loadConfig(configPath) }); err != nil {
			reportError(err)
		}
		return
	case "help", "-h", "--help":
		PrintHelp()
		return
	case "version", "-v", "--version":
		PrintVersion()
		return
	case "logout":
		if err := RunLogoutCmd(sessionPath); err != nil {
			reportError(err)
		}
		return
	case "clear-cache", "clearcache":
		if err := RunClearCacheCmd(sessionPath); err != nil {
			reportError(err)
		}
		return
	case "config-pw", "set-session-password":
		if err := RunSetSessionPasswordCmd(os.Args[2:], sessionPath); err != nil {
			reportError(err)
		}
		return
	}

	// A new session may only be created by "login" (that is where the profile
	// folder is made). Any other command on an unknown profile is almost
	// certainly a typo, and would silently start a brand-new login.
	if profile != "" {
		if command == "login" {
			if err := os.MkdirAll(filepath.Dir(sessionPath), 0o700); err != nil {
				reportError(err)
				return
			}
		} else if !fileExists(sessionPath) {
			reportError(fmt.Errorf("profile %q has no session yet - create it with: tg-dlp login --qr --profile %s", profile, profile))
			return
		}
	}

	// Commands that talk to Telegram need an existing account. Without one
	// we only report it; creating a session (and asking for a session
	// password) is the job of "login".
	if needsAccount(command) && !fileExists(sessionPath) {
		reportError(errNoActiveAccount(profile))
		return
	}

	appID, appHash := loadConfig(configPath)

	switch command {
	case "download", "dl":
		if err := RunDownloadCmd(os.Args[2:], appID, appHash, sessionPath); err != nil {
			reportError(err)
		}
	case "upload", "up":
		if err := RunUploadCmd(os.Args[2:], appID, appHash, sessionPath); err != nil {
			reportError(err)
		}
	case "delete", "del", "rm":
		if err := RunDeleteCmd(os.Args[2:], appID, appHash, sessionPath); err != nil {
			reportError(err)
		}
	case "export":
		if err := RunExportCmd(os.Args[2:], appID, appHash, sessionPath); err != nil {
			reportError(err)
		}
	case "backup":
		if err := RunBackupCmd(os.Args[2:]); err != nil {
			reportError(err)
		}
	case "restore":
		if err := RunRestoreCmd(os.Args[2:], appID, appHash, sessionPath); err != nil {
			reportError(err)
		}
	case "purge", "clear":
		if err := RunPurgeCmd(os.Args[2:], appID, appHash, sessionPath); err != nil {
			reportError(err)
		}
	case "info":
		if err := RunInfoCmd(os.Args[2:], appID, appHash, sessionPath); err != nil {
			reportError(err)
		}
	case "whoami":
		if err := RunWhoamiCmd(os.Args[2:], appID, appHash, sessionPath); err != nil {
			reportError(err)
		}
	case "login":
		var err error
		if explicit {
			// --profile <name> / TG_DLP_PROFILE: re-login that one account.
			err = RunLoginCmd(os.Args[2:], appID, appHash, sessionPath)
		} else {
			// No profile given: ask password -> profile name -> remember time.
			err = RunLoginNewProfileCmd(configDir, os.Args[2:], appID, appHash)
		}
		if err != nil {
			reportError(err)
		}
	case "set-cache", "config-cache":
		if err := RunSetCacheCmd(os.Args[2:], sessionPath); err != nil {
			reportError(err)
		}
		return
	default:
		fmt.Printf("❌ Unknown command: '%s'\n\n", command)
		PrintHelp()
	}
}

// needsAccount reports whether the command requires a logged-in account.
func needsAccount(command string) bool {
	switch command {
	case "download", "dl", "upload", "up", "delete", "del", "rm",
		"export", "restore", "purge", "clear", "info", "whoami":
		return true
	}
	return false
}

// errNoActiveAccount is the message shown when no session exists yet.
func errNoActiveAccount(profile string) error {
	if profile == "" {
		return errors.New("no active account. Log in first with: tg-dlp login --qr")
	}
	return fmt.Errorf("no active account for profile %q. Log in first with: tg-dlp login --qr --profile %s", profile, profile)
}

// loadConfig reads/creates the encrypted API credentials file.
func loadConfig(configPath string) (int, string) {
	appID := DefaultAPIID
	appHash := DefaultAPIHash
	const configPassword = "tg-dlp"

	cyan := "\033[36m"
	green := "\033[32m"
	yellow := "\033[33m"
	red := "\033[31m"
	reset := "\033[0m"

	// ၁။ ဖိုင်ရှိပြီးသားဆိုရင် ဖတ်မယ်
	if data, err := os.ReadFile(configPath); err == nil {
		decData, err := session.DecryptData(data, configPassword)
		if err != nil {
			fmt.Printf("\n%s❌ Invalid config password or corrupted file.%s\n", red, reset)
			os.Exit(1)
		}
		parts := strings.Split(string(decData), "|")
		if len(parts) == 2 {
			appID, _ = strconv.Atoi(parts[0])
			appHash = parts[1]
		}
		if appID <= 0 || appHash == "" {
			fmt.Printf("\n%s❌ Saved API credentials are invalid. Delete %s and run again.%s\n", red, configPath, reset)
			os.Exit(1)
		}
		return appID, appHash
	}

	// ၂။ ဖိုင်မရှိရင် embed လုပ်ထားတဲ့ secret.txt ကို အရင်စစ်မယ်
	if creds := embeddedCredentials(); creds != "" {
		parts := strings.Split(strings.TrimSpace(creds), "|")
		if len(parts) == 2 {
			id, err := strconv.Atoi(strings.TrimSpace(parts[0]))
			hash := strings.TrimSpace(parts[1])
			if err == nil && id != 0 && hash != "" {
				// Default ကို သုံးမယ်
				encData, err := session.EncryptData(fmt.Appendf(nil, "%d|%s", id, hash), configPassword)
				if err == nil {
					_ = os.WriteFile(configPath, encData, 0600)
					fmt.Printf("\n%s✅ Default API credentials loaded and saved to %s%s\n", green, configPath, reset)
				}
				return id, hash
			}
		}
	}

	// ၃။ နှစ်ခုလုံး မရှိရင် User ကို မေးမယ်
	fmt.Printf("\n%s⚠️  Telegram API credentials missing.%s\n", yellow, reset)
	fmt.Printf("%s   (Get them from https://my.telegram.org)%s\n\n", cyan, reset)
	reader := bufio.NewReader(os.Stdin)

	fmt.Printf("%s🆔 Enter API ID:%s ", cyan, reset)
	idStr, _ := reader.ReadString('\n')
	idStr = strings.TrimSpace(idStr)
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		fmt.Printf("%s❌ API ID must be a number.%s\n", red, reset)
		os.Exit(1)
	}
	appID = id

	fmt.Printf("%s🔑 Enter API Hash:%s ", cyan, reset)
	hashStr, _ := reader.ReadString('\n')
	appHash = strings.TrimSpace(hashStr)
	if len(appHash) < 16 {
		fmt.Printf("%s❌ API Hash looks invalid (expected 32 characters).%s\n", red, reset)
		os.Exit(1)
	}

	encData, err := session.EncryptData(fmt.Appendf(nil, "%d|%s", appID, appHash), configPassword)
	if err == nil {
		_ = os.WriteFile(configPath, encData, 0600)
		fmt.Printf("\n%s✅ Encrypted config saved to %s%s\n", green, configPath, reset)
	}
	return appID, appHash
}
