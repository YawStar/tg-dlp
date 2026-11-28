package cmd

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/term"

	"tg-dlp/core/accounts"
)

func isInteractive() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

func printAccounts(list []accounts.Account, current string) {
	fmt.Println("\n👤 Telegram accounts")
	fmt.Println()
	for i, a := range list {
		marker, tag := " ", ""
		if a.Profile == current {
			marker, tag = "●", "  (current)"
		}
		fmt.Printf("  %d. %s %s   [profile: %s]%s\n", i+1, marker, a.Label(), a.ProfileName(), tag)
	}
}

// RunAccountsCmd shows the saved accounts and lets the user switch, add or
// remove one - like the account list of Telegram Desktop.
//
//	tg-dlp accounts            interactive (pick a number)
//	tg-dlp accounts --list     only print the list
//
// current is the profile the commands would use right now; creds loads the
// API ID/hash (only needed to add an account).
func RunAccountsCmd(configDir, current string, args []string, creds func() (int, string)) error {
	fs := flag.NewFlagSet("accounts", flag.ExitOnError)
	listOnly := fs.Bool("list", false, "Only list the accounts")
	_ = fs.Parse(args)

	list := accounts.List(configDir)
	if len(list) == 0 {
		fmt.Println("No saved accounts yet.")
		fmt.Println("Create one with:  tg-dlp login --qr")
		return nil
	}
	printAccounts(list, current)

	if *listOnly || !isInteractive() {
		fmt.Println("\nSwitch with:  tg-dlp switch <name | @username>")
		fmt.Println("One-off:      add --profile <name> to any command")
		return nil
	}

	fmt.Println("\n  +  Add account (QR login)")
	fmt.Println("  -  Remove an account")
	fmt.Println("  n  Rename an account's profile name")
	fmt.Println("  x  Cancel")

	in := bufio.NewReader(os.Stdin)
	choice := strings.ToLower(promptLine(in, "\n👉 Select an account number: "))

	// "r" and "0" are not shown any more but still work (older habits).
	switch choice {
	case "", "x", "0":
		fmt.Println("Cancelled - nothing changed.")
		return nil
	case "+":
		return addAccount(in, configDir, list, creds)
	case "-", "r":
		return removeAccount(in, configDir, list)
	case "n":
		return renameAccount(in, configDir, list)
	}

	n, err := strconv.Atoi(choice)
	if err != nil || n < 1 || n > len(list) {
		return fmt.Errorf("invalid choice %q", choice)
	}
	return activate(configDir, list[n-1])
}

// RunSwitchCmd: "tg-dlp switch <name>" switches directly; without a name it
// opens the same interactive list as "accounts".
func RunSwitchCmd(configDir, current string, args []string, creds func() (int, string)) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return RunAccountsCmd(configDir, current, args, creds)
	}
	a, err := accounts.Find(accounts.List(configDir), strings.Join(args, " "))
	if err != nil {
		return err
	}
	return activate(configDir, a)
}

// RunRenameCmd: "tg-dlp rename <name | @username> <new-name>".
func RunRenameCmd(configDir string, args []string) error {
	if len(args) != 2 {
		fmt.Println("Usage: tg-dlp rename <name | @username> <new-name>")
		fmt.Println("Example: tg-dlp rename default personal")
		return nil
	}
	a, err := accounts.Find(accounts.List(configDir), args[0])
	if err != nil {
		return err
	}
	newName := strings.ToLower(strings.TrimSpace(args[1]))
	if err := accounts.Rename(configDir, a.Profile, newName); err != nil {
		return err
	}
	fmt.Printf("\n✅ Renamed %s: [profile: %s] -> [profile: %s]\n", a.Label(), a.ProfileName(), displayProfile(newName))
	return nil
}

func displayProfile(name string) string {
	if name == "" {
		return "default"
	}
	return name
}

func renameAccount(in *bufio.Reader, configDir string, list []accounts.Account) error {
	n, err := strconv.Atoi(promptLine(in, "\n✏️  Rename which account number? "))
	if err != nil || n < 1 || n > len(list) {
		fmt.Println("Cancelled.")
		return nil
	}
	a := list[n-1]
	fmt.Printf("\n   %s - current profile name: %s\n", a.Label(), a.ProfileName())
	newName := strings.ToLower(promptLine(in, "   New profile name (letters/digits, e.g. personal): "))
	if newName == "" {
		fmt.Println("Cancelled.")
		return nil
	}
	if err := accounts.Rename(configDir, a.Profile, newName); err != nil {
		return err
	}
	fmt.Printf("\n✅ Renamed: [profile: %s] -> [profile: %s]\n", a.ProfileName(), displayProfile(newName))
	return nil
}

func activate(configDir string, a accounts.Account) error {
	if err := accounts.SetActive(configDir, a.Profile); err != nil {
		return fmt.Errorf("cannot save the active account: %w", err)
	}
	fmt.Printf("\n✅ Switched to %s [profile: %s]\n", a.Label(), a.ProfileName())
	fmt.Println("   This is now your current account - all commands will use it.")
	return nil
}

func promptLine(in *bufio.Reader, prompt string) string {
	fmt.Print(prompt)
	line, _ := in.ReadString('\n')
	return strings.TrimSpace(line)
}

func addAccount(in *bufio.Reader, configDir string, list []accounts.Account, creds func() (int, string)) error {
	fmt.Println("\n➕ Add account")
	name := strings.ToLower(promptLine(in, "   Name for this account (letters/digits, e.g. work): "))
	switch {
	case name == "":
		fmt.Println("Cancelled.")
		return nil
	case name == "default" || !accounts.ValidName(name):
		return errors.New("invalid name (use letters, digits, '-' and '_', max 32 characters; 'default' is reserved)")
	}
	for _, a := range list {
		if a.Profile == name {
			return fmt.Errorf("an account named %q already exists", name)
		}
	}

	id, hash := creds()
	path := accounts.SessionPath(configDir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}

	loginErr := RunLoginCmd([]string{"--qr"}, id, hash, path)
	if !fileExists(path) {
		_ = os.Remove(filepath.Dir(path)) // nothing was created: do not leave an empty profile
		if loginErr != nil {
			return loginErr
		}
		return errors.New("account was not added")
	}
	if a, ok := accounts.Get(configDir, name); ok {
		return activate(configDir, a)
	}
	return loginErr
}

func removeAccount(in *bufio.Reader, configDir string, list []accounts.Account) error {
	n, err := strconv.Atoi(promptLine(in, "\n🗑  Remove which account number? "))
	if err != nil || n < 1 || n > len(list) {
		fmt.Println("Cancelled.")
		return nil
	}
	a := list[n-1]
	fmt.Printf("\n⚠️  This deletes the local session of %s [profile: %s].\n", a.Label(), a.ProfileName())
	fmt.Println("   (Your Telegram account itself is not deleted.)")
	if c := strings.ToLower(promptLine(in, "❓ Continue? (y/N): ")); c != "y" && c != "yes" {
		fmt.Println("Cancelled.")
		return nil
	}
	if err := RunLogoutCmd(a.SessionPath); err != nil {
		return err
	}
	if a.Profile != "" {
		_ = os.Remove(filepath.Dir(a.SessionPath)) // only succeeds when the folder is empty
	}
	if accounts.Active(configDir) == a.Profile {
		_ = accounts.SetActive(configDir, "")
	}
	return nil
}
