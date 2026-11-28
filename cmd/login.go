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
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/tg"
	"github.com/skip2/go-qrcode"

	"tg-dlp/core/accounts"
	"tg-dlp/core/client"
	"tg-dlp/core/session"
)

// gotd prints "FLOOD_WAIT (30)", the raw API says "FLOOD_WAIT_30": accept both.
var loginFloodRe = regexp.MustCompile(`FLOOD_(?:PREMIUM_)?WAIT[_\s(]*(\d+)`)

// errLoginFailed is returned after a friendly explanation was already printed.
var errLoginFailed = errors.New("login failed")

// readLine prints prompt and reads a whole line (so "12 345" works too).
func readLine(r *bufio.Reader, prompt string) (string, error) {
	fmt.Print(prompt)
	line, err := r.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// describeSentCode tells the user WHERE Telegram delivered the login code.
//
// This is the key diagnostic: when the "Enter code" prompt appears, Telegram
// has already accepted the request, so a missing code is almost always a
// delivery-channel issue (code inside the Telegram app, SMS delay, call...).
func describeSentCode(sent *tg.AuthSentCode) {
	fmt.Println()
	if sent == nil {
		return
	}
	switch sent.Type.(type) {
	case *tg.AuthSentCodeTypeApp:
		fmt.Println("📲 Telegram sent the code INSIDE the Telegram app - it is NOT an SMS.")
		fmt.Println("   Open Telegram on another device where you are already logged in")
		fmt.Println("   and look at the official chat named \"Telegram\" (service notifications).")
		fmt.Println("   The message starts with \"Login code: ...\".")
	case *tg.AuthSentCodeTypeSMS:
		fmt.Println("💬 Telegram sent the code by SMS to your phone number.")
		fmt.Println("   SMS delivery can take a few minutes (it is often slow or blocked).")
		fmt.Println("   If you are logged in on another device, also check the \"Telegram\" chat there.")
	case *tg.AuthSentCodeTypeCall:
		fmt.Println("📞 Telegram will CALL your phone and read the code out loud.")
	case *tg.AuthSentCodeTypeFlashCall, *tg.AuthSentCodeTypeMissedCall:
		fmt.Println("📞 Telegram will place a short call; the code is in the calling number.")
	case *tg.AuthSentCodeTypeEmailCode:
		fmt.Println("📧 Telegram sent the code to your e-mail address.")
	default:
		fmt.Printf("❓ Telegram sent the code using a different method (%T).\n", sent.Type)
		fmt.Println("   Check the Telegram app on your other devices, SMS and e-mail.")
	}
	fmt.Println("\n   Do NOT restart the login over and over: every new attempt asks for a new")
	fmt.Println("   code and repeated attempts get your number blocked (PHONE_NUMBER_FLOOD).")
	fmt.Println("   Leave this window open and wait for the code. Press Enter on an empty line to cancel.")
}

// loginAuth wraps the standard authenticator and adds a 2FA password prompt.
// The old code always sent an empty password, so accounts with two-step
// verification could never log in.
type loginAuth struct {
	auth.UserAuthenticator
}

func (loginAuth) Password(context.Context) (string, error) {
	pw := session.PromptPassword("\n🔐 Two-step verification is enabled. Enter your Telegram password: ")
	if pw == "" {
		return "", errors.New("empty two-step verification password")
	}
	return pw, nil
}

// explainLoginError prints a readable explanation for common login errors.
func explainLoginError(err error) {
	errStr := err.Error()

	switch {
	case errors.Is(err, context.Canceled):
		fmt.Println("\n🛑 Login cancelled.")

	case strings.Contains(errStr, "PHONE_NUMBER_FLOOD"):
		fmt.Println("\n❌ Telegram has blocked this phone number temporarily.")
		fmt.Println("   You have requested the login code too many times.")
		fmt.Println("   Please wait at least 24 hours before trying again.")

	case strings.Contains(errStr, "FLOOD_WAIT"), strings.Contains(errStr, "FLOOD_PREMIUM_WAIT"):
		waitTime := "a while"
		if m := loginFloodRe.FindStringSubmatch(errStr); len(m) > 1 {
			waitTime = m[1] + " seconds"
		}
		fmt.Printf("\n⏳ Telegram asked you to wait %s before trying again.\n", waitTime)

	case strings.Contains(errStr, "PHONE_CODE_INVALID"):
		fmt.Println("\n❌ The code you entered is invalid. Please try logging in again.")

	case strings.Contains(errStr, "PHONE_CODE_EXPIRED"):
		fmt.Println("\n❌ The code has expired. Please log in again to get a new one.")

	case strings.Contains(errStr, "PHONE_CODE_EMPTY"):
		fmt.Println("\n❌ No code was entered.")

	case strings.Contains(errStr, "PASSWORD_HASH_INVALID"):
		fmt.Println("\n❌ Wrong two-step verification password.")

	case strings.Contains(errStr, "PHONE_NUMBER_INVALID"):
		fmt.Println("\n❌ The phone number is invalid. Use the international format, e.g. +959...")

	case strings.Contains(errStr, "PHONE_NUMBER_BANNED"):
		fmt.Println("\n❌ This phone number is banned by Telegram.")

	case strings.Contains(errStr, "API_ID_PUBLISHED_FLOOD"):
		fmt.Println("\n❌ This API ID/hash is blocked because it is used by too many people.")
		fmt.Println("   Create your own at https://my.telegram.org and use it instead.")

	case strings.Contains(errStr, "API_ID_INVALID"):
		fmt.Println("\n❌ The API ID / API hash is invalid. Delete the saved config and enter them again.")

	case strings.Contains(errStr, "SEND_CODE_UNAVAILABLE"), strings.Contains(errStr, "AUTH_RESTART"):
		fmt.Println("\n❌ Telegram cannot send another code right now. Wait a while and try again.")

	default:
		fmt.Printf("\n❌ Login failed: %v\n", err)
	}
}

// renderQR draws the QR code with half-block characters. Colours are forced
// (black modules on a white background) so it scans on dark terminals too.
func renderQR(content string) string {
	qr, err := qrcode.New(content, qrcode.Low)
	if err != nil {
		return ""
	}
	bm := qr.Bitmap() // true = dark module, includes the quiet zone
	at := func(y, x int) bool { return y < len(bm) && bm[y][x] }

	var sb strings.Builder
	for y := 0; y < len(bm); y += 2 {
		sb.WriteString("   \033[30;47m")
		for x := range bm[y] {
			switch top, bottom := at(y, x), at(y+1, x); {
			case top && bottom:
				sb.WriteString("█")
			case top:
				sb.WriteString("▀")
			case bottom:
				sb.WriteString("▄")
			default:
				sb.WriteString(" ")
			}
		}
		sb.WriteString("\033[0m\n")
	}
	return sb.String()
}

// loginWithQR logs in by scanning a QR code with an already logged-in phone.
// No SMS and no login code are involved, so code-delivery problems cannot happen.
func loginWithQR(ctx context.Context, cli *telegram.Client, dispatcher tg.UpdateDispatcher, qrURLLine bool) error {
	loggedIn := qrlogin.OnLoginToken(dispatcher)

	first := true
	show := func(_ context.Context, token qrlogin.Token) error {
		if qrURLLine {
			fmt.Printf("QR_URL=%s\n", token.URL())
			return nil
		}

		if !first {
			fmt.Print("\033[2J\033[H") // the token changes about every 30 s: redraw
		}
		first = false
		fmt.Println("\n📷 Scan this QR code with Telegram on your phone:")
		fmt.Println("   Settings -> Devices -> Link Desktop Device")
		fmt.Println("   (the phone must be logged in to the account you want to use)")
		fmt.Println()
		if q := renderQR(token.URL()); q != "" {
			fmt.Print(q)
		} else {
			fmt.Printf("   Could not draw the QR code. Link: %s\n", token.URL())
		}
		fmt.Println("\n   The code refreshes automatically. Press Ctrl+C to cancel.")
		return nil
	}

	err := qrAuthWithRetry(ctx, cli.QR(), loggedIn, show)
	if err == nil {
		return nil
	}

	// Two-step verification: the QR was accepted, now the cloud password is needed.
	needPassword := errors.Is(err, auth.ErrPasswordAuthNeeded) ||
		strings.Contains(err.Error(), "SESSION_PASSWORD_NEEDED") ||
		strings.Contains(err.Error(), "2FA required")
	if !needPassword {
		return err
	}
	pw := session.PromptPassword("\n🔐 Two-step verification is enabled. Enter your Telegram password: ")
	if pw == "" {
		return errors.New("empty two-step verification password")
	}
	_, err = cli.Auth().Password(ctx, pw)
	return err
}

// qrAuthWithRetry is qr.Auth with one extra: when Telegram moves the account
// to another data center, the first import can fail with AUTH_TOKEN_EXPIRED
// because connecting to that DC (slow networks) takes longer than the token
// lives. The connection stays open, so importing again with a FRESH token
// is fast. The QR code does not have to be scanned again.
func qrAuthWithRetry(ctx context.Context, qr qrlogin.QR, loggedIn qrlogin.LoggedIn, show func(ctx context.Context, token qrlogin.Token) error) error {
	const importAttempts = 4

	for {
		token, err := qr.Export(ctx)
		if err != nil {
			return err
		}
		if err := show(ctx, token); err != nil {
			return err
		}

		wait := time.Until(token.Expires())
		if wait < time.Second {
			wait = time.Second
		}
		timer := time.NewTimer(wait)
		scanned := false
		select {
		case <-loggedIn:
			scanned = true
		case <-timer.C: // token expired unscanned: show a fresh QR
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
		timer.Stop()
		if !scanned {
			continue
		}

		var lastErr error
		for attempt := 1; attempt <= importAttempts; attempt++ {
			_, err := qr.Import(ctx)
			if err == nil {
				return nil
			}
			if !strings.Contains(err.Error(), "AUTH_TOKEN_EXPIRED") {
				return err
			}
			lastErr = err
			fmt.Printf("\n⏳ Telegram token expired while switching data center (%d/%d), retrying...\n", attempt, importAttempts)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
		return lastErr
	}
}

// RunLoginCmd implements "login" - forces a fresh session.
func RunLoginCmd(args []string, appID int, appHash, sessionPath string) error {
	fs := flag.NewFlagSet("login", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Print(`
Usage: tg-dlp login [--qr] [--qr-url]

Options:
  --qr           Login by scanning a QR code with your phone (no SMS / login code)
  --qr-url  Print QR_URL=<tg://login?token=...> on a single line to stdout
`)
	}
	qrMode := fs.Bool("qr", false, "Login with a QR code")
	qrURLLine := fs.Bool("qr-url-line", false, "Print QR_URL=<tg://login?token=...> line to stdout")
	_ = fs.Parse(args)

	useQR := *qrMode || *qrURLLine

	stdin := bufio.NewReader(os.Stdin)

	// The old session is moved aside (not deleted) so that it can be
	// restored if the new login does not finish.
	backupPath := ""
	if _, err := os.Stat(sessionPath); err == nil {
		fmt.Println("⚠️  A session file already exists.")
		fmt.Println("   Deleting it will require a new login code from Telegram.")
		fmt.Println("   (Frequent login attempts may trigger rate limits.)")

		confirm, _ := readLine(stdin, "\n❓ Do you want to replace it and login again? (y/N): ")
		if c := strings.ToLower(confirm); c != "y" && c != "yes" {
			fmt.Println("\n❌ Cancelled. Your existing session is still valid.")
			return nil
		}

		fmt.Println("\n🔄 Setting the old session aside for a new login...")
		backupPath = sessionPath + ".bak"
		_ = os.Remove(backupPath)
		if err := os.Rename(sessionPath, backupPath); err != nil {
			return fmt.Errorf("cannot move the old session file: %w", err)
		}
	}
	// The cached password belongs to the old session: it must never be reused.
	session.ClearPasswordCache(sessionPath)

	success := false
	defer func() {
		if backupPath == "" {
			if !success {
				// Nothing to restore and the login did not finish: do not leave
				// a session file without an account behind.
				_ = os.Remove(sessionPath)
				_ = os.Remove(accounts.MetaPath(sessionPath))
				session.ClearPasswordCache(sessionPath)
			}
			return
		}
		if success {
			_ = os.Remove(backupPath)
			return
		}
		// Login did not finish: put the previous session back.
		_ = os.Remove(sessionPath)
		if err := os.Rename(backupPath, sessionPath); err == nil {
			session.ClearPasswordCache(sessionPath)
			fmt.Println("↩️  Login was not completed - your previous session was restored.")
		}
	}()

	// QR login needs an update handler to learn that the code was scanned.
	var dispatcher tg.UpdateDispatcher
	var handler telegram.UpdateHandler
	if useQR {
		dispatcher = tg.NewUpdateDispatcher()
		handler = dispatcher
	}

	cli, err := client.GetClientWithHandler(appID, appHash, sessionPath, false, "", handler)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return cli.Run(ctx, func(ctx context.Context) error {
		if useQR {
			if err := loginWithQR(ctx, cli, dispatcher, *qrURLLine); err != nil {
				explainLoginError(err)
				return errLoginFailed
			}
			success = true
			client.RememberAccount(ctx, cli)
			fmt.Println("\n✅ Successfully logged in with QR code and encrypted session saved!")
			return nil
		}

		fmt.Println("\n🔑 Login required.")
		phone, err := readLine(stdin, "📞 Enter phone number (+959...): ")
		if err != nil || phone == "" {
			fmt.Println("\n❌ A phone number is required.")
			return errLoginFailed
		}

		codePrompt := auth.CodeAuthenticatorFunc(func(ctx context.Context, sent *tg.AuthSentCode) (string, error) {
			// Reaching this point means Telegram ACCEPTED the request.
			describeSentCode(sent)

			code, err := readLine(stdin, "\n🔢 Enter code: ")
			if err != nil {
				return "", err
			}
			// Telegram shows codes like "12 345" or "12-345".
			code = strings.NewReplacer(" ", "", "-", "").Replace(code)
			if code == "" {
				return "", context.Canceled
			}
			return code, nil
		})

		flow := auth.NewFlow(
			loginAuth{auth.Constant(phone, "", codePrompt)},
			auth.SendCodeOptions{},
		)

		if err := flow.Run(ctx, cli.Auth()); err != nil {
			explainLoginError(err)
			return errLoginFailed
		}

		success = true
		client.RememberAccount(ctx, cli)
		fmt.Println("\n✅ Successfully logged in and encrypted session saved!")
		return nil
	})
}

// RunLoginNewProfileCmd is "login" without --profile in the multi-account
// layout. Every login creates (or replaces) a named account, so the steps are:
//
//  1. new session password (+ confirm)
//  2. profile name  -> ~/.tg-dlp/profiles/<name>/session.enc
//  3. how long to remember the password
//  4. login (QR / phone)
//
// On success the new account becomes the active one.
func RunLoginNewProfileCmd(configDir string, args []string, appID int, appHash string) error {
	if !isInteractive() {
		return errors.New("login needs an interactive terminal, or give the account name: tg-dlp login --qr --profile <name>")
	}

	// 1. session password (asked before the profile name)
	password := client.PromptNewSessionPassword()

	// 2. profile name
	in := bufio.NewReader(os.Stdin)
	var name string
	for {
		fmt.Println("\n👤 Account name")
		name = strings.ToLower(promptLine(in, "   Name for this account (letters/digits, e.g. personal) [Enter = cancel]: "))
		if name == "" {
			fmt.Println("Cancelled.")
			return nil
		}
		if name == "default" || !accounts.ValidName(name) {
			fmt.Println("❌ Invalid name (use letters, digits, '-' and '_', max 32 characters; 'default' is reserved).")
			continue
		}
		break
	}

	sessionPath := accounts.SessionPath(configDir, name)
	existed := fileExists(sessionPath)
	if err := os.MkdirAll(filepath.Dir(sessionPath), 0o700); err != nil {
		return err
	}

	// 3 + 4. GetClient asks "how long to remember" and RunLoginCmd logs in.
	client.PresetNewPassword(password)
	loginErr := RunLoginCmd(args, appID, appHash, sessionPath)
	client.PresetNewPassword("") // never leave it behind

	if !fileExists(sessionPath) {
		if !existed {
			_ = os.Remove(filepath.Dir(sessionPath)) // do not leave an empty profile folder
		}
		if loginErr != nil {
			return loginErr
		}
		return errors.New("account was not added")
	}
	if a, ok := accounts.Get(configDir, name); ok {
		if err := activate(configDir, a); err != nil {
			return err
		}
	}
	return loginErr
}

// RunLogoutCmd clears the cached password AND deletes the session file.
func RunLogoutCmd(sessionPath string) error {
	fmt.Println("🔄 Clearing cached session password and deleting session file...")
	session.ClearPasswordCache(sessionPath)

	err := os.Remove(sessionPath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to delete session file: %w", err)
	}
	_ = os.Remove(accounts.MetaPath(sessionPath)) // saved display name

	fmt.Println("✅ Session cleared successfully.")
	fmt.Println("   You will need to log in again next time.")
	return nil
}

// RunClearCacheCmd clears only the cache (session file is untouched).
func RunClearCacheCmd(sessionPath string) error {
	fmt.Println("🔄 Clearing cached session password (Session file is untouched)...")
	session.ClearPasswordCache(sessionPath)
	fmt.Println("✅ Cache cleared successfully.")
	fmt.Println("   You will need to enter the password again next time.")
	fmt.Println("   (Your Telegram session is still valid. No login code required.)")
	return nil
}
