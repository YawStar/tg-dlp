package cmd

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	gotdsession "github.com/gotd/td/session"
	"github.com/gotd/td/session/tdesktop"

	"tg-dlp/core/client"
	"tg-dlp/core/session"
)

// desktopCandidates lists the usual places of Telegram Desktop's "tdata" folder.
func desktopCandidates() []string {
	home, _ := os.UserHomeDir()
	switch goruntime.GOOS {
	case "windows":
		if appData := os.Getenv("APPDATA"); appData != "" {
			return []string{filepath.Join(appData, "Telegram Desktop", "tdata")}
		}
	case "darwin":
		return []string{filepath.Join(home, "Library", "Application Support", "Telegram Desktop", "tdata")}
	default:
		return []string{
			filepath.Join(home, ".local", "share", "TelegramDesktop", "tdata"),
			filepath.Join(home, ".var", "app", "org.telegram.desktop", "data", "TelegramDesktop", "tdata"),
			filepath.Join(home, "snap", "telegram-desktop", "current", ".local", "share", "TelegramDesktop", "tdata"),
		}
	}
	return nil
}

// isTData reports whether dir looks like a tdata folder.
func isTData(dir string) bool {
	for _, name := range []string{"key_datas", "key_data"} {
		if st, err := os.Stat(filepath.Join(dir, name)); err == nil && !st.IsDir() {
			return true
		}
	}
	return false
}

func importReadLine(r *bufio.Reader, prompt string) string {
	fmt.Print(prompt)
	line, _ := r.ReadString('\n')
	return strings.TrimSpace(line)
}

// askNewSessionPassword asks for the password that protects the local session file.
func askNewSessionPassword() string {
	fmt.Println("\n🔐 Choose a password for the local session file.")
	fmt.Println("   (This is NOT your Telegram password.)")
	for {
		p1 := session.PromptPassword("🔑 New session password (min 4 characters): ")
		p2 := session.PromptPassword("🔁 Confirm password: ")
		switch {
		case p1 != p2:
			fmt.Println("❌ Passwords do not match. Try again.")
		case len(p1) < 4:
			fmt.Println("❌ Password must be at least 4 characters.")
		default:
			return p1
		}
	}
}

// RunImportDesktopCmd implements "import-desktop": it reads the login of an
// installed Telegram Desktop (its "tdata" folder) and stores it as an
// encrypted tg-dlp session - no phone number and no login code needed.
func RunImportDesktopCmd(args []string, appID int, appHash, sessionPath string) error {
	fs := flag.NewFlagSet("import-desktop", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Print(`
Usage: tg-dlp import-desktop [options]

Imports the login of Telegram Desktop (no login code needed).

Options:
  --path string     Path of the "tdata" folder (auto-detected by default)
  --account int     Account number when several are logged in (1, 2, ...)
`)
	}
	pathFlag := fs.String("path", "", "Path of the tdata folder")
	accFlag := fs.Int("account", 0, "Account number (1-based)")
	_ = fs.Parse(args)

	stdin := bufio.NewReader(os.Stdin)

	// 1. locate tdata
	root := strings.TrimSpace(*pathFlag)
	switch {
	case root == "":
		for _, c := range desktopCandidates() {
			if isTData(c) {
				root = c
				break
			}
		}
		if root == "" {
			return errors.New("Telegram Desktop 'tdata' folder not found - pass it with --path")
		}
	case !isTData(root):
		if sub := filepath.Join(root, "tdata"); isTData(sub) {
			root = sub
		} else {
			return fmt.Errorf("'%s' does not look like a tdata folder (key_datas not found)", root)
		}
	}
	fmt.Printf("📂 Using tdata: %s\n", root)

	fmt.Println("\n⚠️  Important:")
	fmt.Println("   This copies the SAME login key that Telegram Desktop uses.")
	fmt.Println("   If Desktop and tg-dlp run at the same time, Telegram can detect the key")
	fmt.Println("   being used twice (AUTH_KEY_DUPLICATED) and terminate that session,")
	fmt.Println("   which logs you out of Desktop. Close Telegram Desktop completely first")
	fmt.Println("   and do not open it again while you use tg-dlp.")
	if c := strings.ToLower(importReadLine(stdin, "\n❓ Telegram Desktop is closed - continue? (y/N): ")); c != "y" && c != "yes" {
		fmt.Println("\n❌ Cancelled.")
		return nil
	}

	// 2. read the accounts (with the local passcode when one is set)
	accounts, err := tdesktop.Read(root, nil)
	if err != nil {
		fmt.Println("\n🔒 tdata could not be read without a passcode.")
		pass := session.PromptPassword("🔑 Telegram Desktop local passcode: ")
		accounts, err = tdesktop.Read(root, []byte(pass))
		if err != nil {
			return fmt.Errorf("cannot read tdata (wrong passcode or unsupported format): %w", err)
		}
	}
	if len(accounts) == 0 {
		return errors.New("no logged-in account found in tdata")
	}

	idx := *accFlag - 1
	if *accFlag == 0 {
		idx = 0
		if len(accounts) > 1 {
			fmt.Printf("\n👥 %d accounts found in tdata.\n", len(accounts))
			n, _ := strconv.Atoi(importReadLine(stdin, fmt.Sprintf("👉 Which one? (1-%d): ", len(accounts))))
			idx = n - 1
		}
	}
	if idx < 0 || idx >= len(accounts) {
		return fmt.Errorf("invalid account number (found %d account(s))", len(accounts))
	}

	data, err := gotdsession.TDesktopSession(accounts[idx])
	if err != nil {
		return fmt.Errorf("cannot convert the Desktop session: %w", err)
	}

	// 3. set the old session aside (restored if anything fails)
	backupPath := ""
	if _, err := os.Stat(sessionPath); err == nil {
		fmt.Println("\n⚠️  A tg-dlp session already exists and will be replaced.")
		if c := strings.ToLower(importReadLine(stdin, "❓ Continue? (y/N): ")); c != "y" && c != "yes" {
			fmt.Println("\n❌ Cancelled. Your existing session is untouched.")
			return nil
		}
		backupPath = sessionPath + ".bak"
		_ = os.Remove(backupPath)
		if err := os.Rename(sessionPath, backupPath); err != nil {
			return fmt.Errorf("cannot move the old session file: %w", err)
		}
	}
	session.ClearPasswordCache(sessionPath)

	success := false
	defer func() {
		if backupPath == "" {
			return
		}
		if success {
			_ = os.Remove(backupPath)
			return
		}
		_ = os.Remove(sessionPath)
		if err := os.Rename(backupPath, sessionPath); err == nil {
			session.ClearPasswordCache(sessionPath)
			fmt.Println("↩️  Import failed - your previous session was restored.")
		}
	}()

	// 4. store it encrypted
	password := askNewSessionPassword()
	storage := &session.EncryptedSessionStorage{Path: sessionPath, Password: password}
	loader := gotdsession.Loader{Storage: storage}
	if err := loader.Save(context.Background(), data); err != nil {
		return fmt.Errorf("cannot save the session: %w", err)
	}
	// Remembered for 30 minutes so the check below does not ask again;
	// change it any time with "tg-dlp set-cache".
	session.SavePasswordToCache(sessionPath, password, 30*time.Minute)

	// 5. verify that Telegram accepts the imported key
	cli, err := client.GetClient(appID, appHash, sessionPath, false, "")
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return cli.Run(ctx, func(ctx context.Context) error {
		status, err := cli.Auth().Status(ctx)
		if err != nil {
			return fmt.Errorf("cannot verify the imported session: %w", err)
		}
		if !status.Authorized {
			return errors.New("Telegram rejected the imported session (it may have been terminated on the phone)")
		}
		who := "your account"
		if u := status.User; u != nil {
			who = strings.TrimSpace(u.FirstName)
			if u.Username != "" {
				who += " (@" + u.Username + ")"
			}
		}
		success = true
		client.RememberAccount(ctx, cli)
		fmt.Printf("\n✅ Imported! Logged in as %s.\n", who)
		fmt.Println("   You can now run: tg-dlp dl -u <link>")
		return nil
	})
}
