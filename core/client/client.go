package client

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/cenkalti/backoff/v4"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/tg"
	"golang.org/x/net/proxy"

	"tg-dlp/core/accounts"
	"tg-dlp/core/middlewares"
	"tg-dlp/core/session"
	"tg-dlp/pkg/runtime"
)

const (
	maxPasswordAttempts = 3
	unexpired           = 100 * 365 * 24 * time.Hour
)

// currentSessionPath is the session file of the client built by GetClient.
// It lets CheckAuth/RememberAccount store the account's display name
// without every command having to pass the path around.
var currentSessionPath string

// Tuning switches on tdl-style connection handling (silent reconnect, retry
// of server errors, per-request FLOOD_WAIT). It is nil for commands that do
// not need it (login, ...), which keeps their behaviour unchanged.
type Tuning struct {
	// RootCtx stops the "wait for the connection" loop on Ctrl+C.
	RootCtx          context.Context
	ReconnectTimeout time.Duration // 0 = wait forever
}

var tuning *Tuning

// SetTuning enables the tdl-style middlewares for clients built afterwards.
func SetTuning(t Tuning) {
	if t.RootCtx == nil {
		t.RootCtx = context.Background()
	}
	tuning = &t
}

// ErrInvalidPassword is returned after too many wrong session passwords.
var ErrInvalidPassword = errors.New("invalid password")

// getSystemProxy returns the first non-empty proxy env var.
func getSystemProxy() string {
	vars := []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"}
	for _, v := range vars {
		if val := os.Getenv(v); val != "" {
			return val
		}
	}
	return ""
}

type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// proxyDialer builds a dialer for socks5:// and http(s):// proxies.
func proxyDialer(u *url.URL) (dialFunc, error) {
	switch strings.ToLower(u.Scheme) {
	case "socks5", "socks5h", "socks":
		var creds *proxy.Auth
		if u.User != nil {
			pw, _ := u.User.Password()
			creds = &proxy.Auth{User: u.User.Username(), Password: pw}
		}
		d, err := proxy.SOCKS5("tcp", u.Host, creds, &net.Dialer{Timeout: 30 * time.Second})
		if err != nil {
			return nil, err
		}
		if cd, ok := d.(proxy.ContextDialer); ok {
			return cd.DialContext, nil
		}
		return func(_ context.Context, network, addr string) (net.Conn, error) {
			return d.Dial(network, addr)
		}, nil
	case "http", "https":
		return httpConnectDialer(u), nil
	}
	return nil, fmt.Errorf("unsupported proxy scheme %q (use socks5:// or http://)", u.Scheme)
}

// bufferedConn returns bytes that the proxy handshake reader already buffered.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// httpConnectDialer tunnels TCP through an HTTP proxy with CONNECT.
func httpConnectDialer(u *url.URL) dialFunc {
	return func(ctx context.Context, _, addr string) (net.Conn, error) {
		hostPort := u.Host
		if u.Port() == "" {
			hostPort = net.JoinHostPort(u.Hostname(), "80")
		}
		var d net.Dialer
		conn, err := d.DialContext(ctx, "tcp", hostPort)
		if err != nil {
			return nil, err
		}

		req := &http.Request{
			Method: http.MethodConnect,
			URL:    &url.URL{Opaque: addr},
			Host:   addr,
			Header: make(http.Header),
		}
		if u.User != nil {
			pw, _ := u.User.Password()
			req.SetBasicAuth(u.User.Username(), pw)
		}

		deadline := time.Now().Add(30 * time.Second)
		if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
			deadline = dl
		}
		_ = conn.SetDeadline(deadline)

		if err := req.Write(conn); err != nil {
			_ = conn.Close()
			return nil, err
		}
		br := bufio.NewReader(conn)
		resp, err := http.ReadResponse(br, req)
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			_ = conn.Close()
			return nil, fmt.Errorf("proxy CONNECT failed: %s", resp.Status)
		}
		_ = conn.SetDeadline(time.Time{})
		if br.Buffered() > 0 {
			return &bufferedConn{Conn: conn, r: br}, nil
		}
		return conn, nil
	}
}

// askSessionPassword prompts for the session password; the password is
// verified against the session file, with a limited number of attempts.
func askSessionPassword(sessionPath string) (string, error) {
	for attempt := 1; attempt <= maxPasswordAttempts; attempt++ {
		password := session.PromptPassword("\n🔑 Enter session file password: ")
		storage := &session.EncryptedSessionStorage{Path: sessionPath, Password: password}
		if _, err := storage.LoadSession(context.Background()); err == nil {
			return password, nil
		} else if !strings.Contains(err.Error(), "incorrect password") {
			return "", err
		}
		fmt.Printf("❌ Incorrect password (%d/%d).\n", attempt, maxPasswordAttempts)
	}
	return "", ErrInvalidPassword
}

func askCacheDuration() time.Duration {
	fmt.Println("\n⏱  How long should I remember this password?")
	fmt.Println("   1. 30 mins (Default)")
	fmt.Println("   2. 1 hour")
	fmt.Println("   3. 2 hours")
	fmt.Println("   4. 3 hours")
	fmt.Println("   5. Once (Do not cache)")
	fmt.Println("   0. Until session expires (Unexpired)")
	fmt.Print("\n👉 Choose an option: ")

	var choice string
	_, _ = fmt.Scanln(&choice)

	switch choice {
	case "1", "":
		return 30 * time.Minute
	case "2":
		return time.Hour
	case "3":
		return 2 * time.Hour
	case "4":
		return 3 * time.Hour
	case "5":
		return 0 // do not cache
	case "0":
		return unexpired
	}
	fmt.Println("⚠ Invalid choice. Using default (30 mins).")
	return 30 * time.Minute
}

// presetPassword is a new session password that was already asked for (see
// PresetNewPassword). GetClient uses it instead of asking again.
var presetPassword string

// PresetNewPassword hands GetClient a new session password so that it does
// not prompt for one. "login" uses it to ask for the password first, then the
// profile name, and only then (inside GetClient) how long to remember it.
func PresetNewPassword(pw string) { presetPassword = pw }

// PromptNewSessionPassword asks for a NEW session password (with confirmation)
// until a valid one is entered.
func PromptNewSessionPassword() string {
	fmt.Print("\n🔐 No secure session found. Create a new one please.\n")
	fmt.Print("⚠️  Note: This is NOT your Telegram account password.\n")
	fmt.Print("   It is a new password to secure your local session file.\n\n")

	for {
		pass1 := session.PromptPassword("🔑 Set a new password for session file (Min 4 characters): ")
		pass2 := session.PromptPassword("🔁 Confirm password: ")
		if pass1 != pass2 {
			fmt.Println("❌ Passwords do not match. Try again.")
			continue
		}
		if len(pass1) < 4 {
			fmt.Println("❌ Password must be at least 4 characters.")
			continue
		}
		fmt.Println("✅ Session password set successfully.")
		return pass1
	}
}

// GetClient builds a telegram.Client with encrypted session storage.
func GetClient(appID int, appHash, sessionPath string, noProxy bool, proxyStr string) (*telegram.Client, error) {
	return GetClientWithHandler(appID, appHash, sessionPath, noProxy, proxyStr, nil)
}

// GetClientWithHandler is GetClient with an update handler. QR login needs one:
// Telegram announces "the QR code was scanned" through an update.
func GetClientWithHandler(appID int, appHash, sessionPath string, noProxy bool, proxyStr string, handler telegram.UpdateHandler) (*telegram.Client, error) {
	currentSessionPath = sessionPath
	_, statErr := os.Stat(sessionPath)
	isNew := os.IsNotExist(statErr)

	var password string

	if isNew {
		session.ClearPasswordCache(sessionPath)
		if pw, ok := session.LoadPendingPassword(sessionPath); ok && len(pw) >= 4 {
			// Set earlier with "tg-dlp config-session-password <pw>":
			// no new/confirm prompts, no cache question.
			password = pw
			fmt.Println("\n🔐 Using the session password you set with config-session-password.")
			session.SavePasswordToCache(sessionPath, password, 30*time.Minute)
			fmt.Println("✅ Password will be remembered for 30m0s. (Change: tg-dlp config-cache <0-5>)")
		} else {
			if presetPassword != "" {
				// Already chosen by "login" (password -> profile name -> here).
				password = presetPassword
				presetPassword = ""
			} else {
				password = PromptNewSessionPassword()
			}

			if duration := askCacheDuration(); duration > 0 {
				session.SavePasswordToCache(sessionPath, password, duration)
				if duration == unexpired {
					fmt.Println("✅ Password will be remembered until the session file is deleted.")
				} else {
					fmt.Printf("✅ Password will be remembered for %v.\n", duration)
				}
			} else {
				session.ClearPasswordCache(sessionPath)
				fmt.Println("✅ Password will not be cached.")
			}
		}
	} else {
		session.ClearPendingPassword(sessionPath)
		if cached, found := session.LoadPasswordFromCache(sessionPath); found {
			storage := &session.EncryptedSessionStorage{Path: sessionPath, Password: cached}
			if _, err := storage.LoadSession(context.Background()); err == nil {
				password = cached
				runtime.DebugLog("🔓 Using cached password.")
			} else {
				session.ClearPasswordCache(sessionPath)
				fmt.Print("⚠️  Cached password is invalid. Please enter manually.\n\n")
			}
		}

		if password == "" {
			p, err := askSessionPassword(sessionPath)
			if err != nil {
				if errors.Is(err, ErrInvalidPassword) {
					session.ClearPasswordCache(sessionPath)
				}
				return nil, err
			}
			password = p

			if duration := askCacheDuration(); duration > 0 {
				session.SavePasswordToCache(sessionPath, password, duration)
				if duration == unexpired {
					fmt.Println("✅ Password will be remembered until the session file is deleted.")
				} else {
					fmt.Printf("✅ Password will be remembered for %v.\n", duration)
				}
			} else {
				session.ClearPasswordCache(sessionPath)
				fmt.Println("✅ Password will not be cached.")
			}
		}
	}

	storage := &session.EncryptedSessionStorage{Path: sessionPath, Password: password}
	opts := telegram.Options{SessionStorage: storage, UpdateHandler: handler}
	if t := tuning; t != nil {
		timeout := t.ReconnectTimeout
		opts.Middlewares = middlewares.Default(t.RootCtx, timeout)
		opts.ReconnectionBackoff = func() backoff.BackOff { return middlewares.NewBackoff(timeout) }
		opts.RetryInterval = 5 * time.Second
		opts.MaxRetries = 5
		opts.DialTimeout = 10 * time.Second
	}

	if !noProxy {
		proxyStr = strings.TrimSpace(proxyStr)
		explicit := proxyStr != ""
		if !explicit {
			proxyStr = getSystemProxy()
		}
		if proxyStr != "" {
			if !strings.Contains(proxyStr, "://") {
				proxyStr = "http://" + proxyStr
			}
			dial, err := buildProxy(proxyStr)
			switch {
			case err == nil:
				opts.Resolver = dcs.Plain(dcs.PlainOptions{Dial: dcs.DialFunc(dial)})
			case explicit:
				return nil, fmt.Errorf("proxy: %w", err)
			default:
				fmt.Printf("⚠ Ignoring system proxy: %v\n", err)
			}
		}
	}

	return telegram.NewClient(appID, appHash, opts), nil
}

func buildProxy(proxyStr string) (dialFunc, error) {
	u, err := url.Parse(proxyStr)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid proxy URL")
	}
	dial, err := proxyDialer(u)
	if err != nil {
		return nil, err
	}
	// Never print credentials.
	fmt.Printf("🌐 Using proxy: %s://%s\n", u.Scheme, u.Host)
	return dial, nil
}

// passwordPrompter asks for the Telegram 2FA ("cloud") password only when
// the server actually requires it. The old code always sent an empty
// password, so accounts with two-step verification could never log in.
type passwordPrompter struct {
	auth.UserAuthenticator
}

func (passwordPrompter) Password(context.Context) (string, error) {
	pw := session.PromptPassword("🔐 Two-step verification is enabled. Enter your Telegram password: ")
	if pw == "" {
		return "", errors.New("empty two-step verification password")
	}
	return pw, nil
}

// Authenticate runs the interactive phone/code/2FA login.
func Authenticate(ctx context.Context, client *telegram.Client) error {
	fmt.Println("\n🔑 Login required.")
	var phone string
	fmt.Print("📞 Enter phone number (+959...): ")
	_, _ = fmt.Scanln(&phone)
	phone = strings.TrimSpace(phone)
	if phone == "" {
		return errors.New("phone number is required")
	}

	codePrompt := auth.CodeAuthenticatorFunc(func(ctx context.Context, sentCode *tg.AuthSentCode) (string, error) {
		var code string
		fmt.Print("🔢 Enter code: ")
		_, _ = fmt.Scanln(&code)
		code = strings.TrimSpace(code)
		if code == "" {
			return "", errors.New("login code is required")
		}
		return code, nil
	})

	flow := auth.NewFlow(
		passwordPrompter{auth.Constant(phone, "", codePrompt)},
		auth.SendCodeOptions{},
	)
	return flow.Run(ctx, client.Auth())
}

// ErrNotLoggedIn is returned when a session file exists but holds no logged-in
// account (for example a login that was never finished).
var ErrNotLoggedIn = errors.New("no active account (not logged in). Log in first with: tg-dlp login --qr")

// CheckAuth ensures the client is authorized. It never starts a login: logging
// in is the job of "tg-dlp login" only. Without an account it returns
// ErrNotLoggedIn.
func CheckAuth(ctx context.Context, client *telegram.Client) error {
	status, err := client.Auth().Status(ctx)
	if err != nil {
		return err
	}
	if !status.Authorized {
		return ErrNotLoggedIn
	}
	RememberAccount(ctx, client)
	runtime.DebugLog("✅ Connected to Telegram successfully!")
	return nil
}

// RememberAccount stores the account's display name next to the session file
// so "tg-dlp accounts" can show real names. Best effort: errors are ignored.
func RememberAccount(ctx context.Context, client *telegram.Client) {
	if currentSessionPath == "" {
		return
	}
	status, err := client.Auth().Status(ctx)
	if err != nil || !status.Authorized || status.User == nil {
		return
	}
	u := status.User
	_ = accounts.SaveMeta(currentSessionPath, accounts.Meta{
		ID:       u.ID,
		Name:     strings.TrimSpace(u.FirstName + " " + u.LastName),
		Username: u.Username,
	})
}

// NewAPI wraps telegram.Client into tg.Client for direct API calls.
func NewAPI(cli *telegram.Client) *tg.Client {
	return tg.NewClient(cli)
}
