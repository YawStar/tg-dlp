package runtime

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

const GitHubRepo = "YawStar/tg-dlp"

type GitHubRelease struct {
	TagName string `json:"tag_name"`
	HTMLURL string `json:"html_url"`
	Assets  []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

// compareVersions က Version နှစ်ခုကို နှိုင်းယှဉ်ပေးပါတယ်
func compareVersions(latest, current string) int {
	lParts := strings.Split(latest, ".")
	cParts := strings.Split(current, ".")
	maxLen := len(lParts)
	if len(cParts) > maxLen {
		maxLen = len(cParts)
	}
	for i := 0; i < maxLen; i++ {
		var lNum, cNum int
		if i < len(lParts) {
			lNum, _ = strconv.Atoi(lParts[i])
		}
		if i < len(cParts) {
			cNum, _ = strconv.Atoi(cParts[i])
		}
		if lNum > cNum {
			return 1
		}
		if lNum < cNum {
			return -1
		}
	}
	return 0
}

// CheckForUpdates က GitHub မှာ Version အသစ် ရှိမရှိ စစ်ဆေးပေးပါတယ်
func CheckForUpdates() {
	currentVersion := Version
	if currentVersion == "" || currentVersion == "dev" {
		return
	}

	client := http.Client{Timeout: 15 * time.Second}
	url := fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", GitHubRepo)
	resp, err := client.Get(url)
	if err != nil {
		fmt.Println("⚠ Could not check for updates (Network error).")
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		fmt.Println("⚠ Could not check for updates (No release found).")
		return
	}

	var release GitHubRelease
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return
	}

	latestVer := strings.TrimPrefix(release.TagName, "v")
	currentVer := strings.TrimPrefix(currentVersion, "v")

	if compareVersions(latestVer, currentVer) == 1 {
		yellow := "\033[33m"
		green := "\033[32m"
		reset := "\033[0m"

		fmt.Printf("\n%s==================================================%s\n", yellow, reset)
		fmt.Printf("%s✨ Update Available!%s\n", green, reset)
		fmt.Printf("   Current: %s%s%s\n", yellow, currentVer, reset)
		fmt.Printf("   Latest:  %s%s%s\n", green, latestVer, reset)
		fmt.Printf("   Download: %s\n", release.HTMLURL)
		fmt.Printf("%s==================================================%s\n\n", yellow, reset)

		fmt.Print("Do you want to download and install the update? [y/N]: ")
		reader := bufio.NewReader(os.Stdin)
		input, _ := reader.ReadString('\n')
		input = strings.ToLower(strings.TrimSpace(input))

		if input == "y" || input == "yes" {
			downloadUpdate(release)
		} else {
			fmt.Println("Update skipped. You can update later using --update.")
		}
	} else {
		fmt.Printf("\n✅ You are using the latest version (%s).\n\n", currentVer)
	}
}

// archiveSuffix returns the release-asset suffix for this OS/arch
// (names come from .goreleaser.yaml), or "" if there is no build for it.
func archiveSuffix() string {
	switch runtime.GOOS {
	case "windows":
		switch runtime.GOARCH {
		case "amd64":
			return "windows_x64.zip"
		case "386":
			return "windows_x86.zip"
		case "arm64":
			return "windows_arm64.zip"
		}
	case "linux":
		switch runtime.GOARCH {
		case "amd64":
			return "linux_amd64.tar.gz"
		case "386":
			return "linux_i386.tar.gz"
		case "arm64":
			return "linux_arm64.tar.gz"
		case "arm":
			// GOARM is a BUILD setting, not an environment variable of the
			// running program: read it from the embedded build info.
			goarm := "7"
			if info, ok := debug.ReadBuildInfo(); ok {
				for _, kv := range info.Settings {
					if kv.Key == "GOARM" && kv.Value != "" {
						goarm = strings.TrimPrefix(kv.Value, "v")
					}
				}
			}
			return "linux_armv" + goarm + ".tar.gz"
		}
	case "darwin":
		switch runtime.GOARCH {
		case "amd64":
			return "macos_amd64.tar.gz"
		case "arm64":
			return "macos_arm64.tar.gz"
		}
	}
	return ""
}

// expectedChecksum looks the archive up in the release's checksums.txt.
func expectedChecksum(client *http.Client, release GitHubRelease, assetName string) (string, error) {
	var url string
	for _, a := range release.Assets {
		if strings.EqualFold(a.Name, "checksums.txt") {
			url = a.BrowserDownloadURL
		}
	}
	if url == "" {
		return "", fmt.Errorf("release has no checksums.txt")
	}
	resp, err := client.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("checksums.txt: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == assetName {
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("no checksum listed for %s", assetName)
}

// CleanupOldBinary removes the "<exe>.old" file left behind by a Windows update.
func CleanupOldBinary() {
	if exe, err := os.Executable(); err == nil {
		_ = os.Remove(exe + ".old")
	}
}

// downloadUpdate က Update ကို ဒေါင်းပြီး အစားထိုးပေးပါတယ်
func downloadUpdate(release GitHubRelease) {
	osName := runtime.GOOS
	expectedName := archiveSuffix()
	if expectedName == "" {
		// (The old code used "" here, and strings.Contains(x, "") is always
		// true, so it would have installed the FIRST asset of the release.)
		fmt.Printf("❌ No prebuilt release for %s/%s. Please build from source.\n", osName, runtime.GOARCH)
		return
	}

	var downloadURL, assetName string
	for _, asset := range release.Assets {
		if strings.HasSuffix(strings.ToLower(asset.Name), expectedName) {
			downloadURL, assetName = asset.BrowserDownloadURL, asset.Name
			break
		}
	}
	if downloadURL == "" {
		fmt.Printf("❌ Could not find a suitable archive for your system (%s/%s) in the latest release.\n", osName, runtime.GOARCH)
		return
	}

	client := &http.Client{Timeout: 5 * time.Minute}

	// Verify the download against the published SHA-256 before replacing the binary.
	wantSum, sumErr := expectedChecksum(client, release, assetName)
	if sumErr != nil {
		fmt.Printf("⚠ Cannot verify the download (%v).\n", sumErr)
		fmt.Print("  Install WITHOUT verification? [y/N]: ")
		in, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if v := strings.ToLower(strings.TrimSpace(in)); v != "y" && v != "yes" {
			fmt.Println("Update cancelled.")
			return
		}
	}

	fmt.Printf("📥 Downloading %s...\n", assetName)
	resp, err := client.Get(downloadURL)
	if err != nil {
		fmt.Printf("❌ Download failed: %v\n", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Printf("❌ Download failed: HTTP %d\n", resp.StatusCode)
		return
	}

	exePath, err := os.Executable()
	if err != nil {
		fmt.Printf("❌ Could not find current executable path: %v\n", err)
		return
	}

	archivePath := exePath + ".tar.gz"
	if strings.HasSuffix(expectedName, ".zip") {
		archivePath = exePath + ".zip"
	}
	out, err := os.Create(archivePath)
	if err != nil {
		fmt.Printf("❌ Could not create archive file: %v\n", err)
		return
	}
	hasher := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, hasher), resp.Body)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		fmt.Printf("❌ Failed to save archive: %v\n", err)
		os.Remove(archivePath)
		return
	}
	if sumErr == nil {
		if got := hex.EncodeToString(hasher.Sum(nil)); got != wantSum {
			fmt.Println("❌ Checksum mismatch - the download is corrupt or has been tampered with. Update aborted.")
			os.Remove(archivePath)
			return
		}
		fmt.Println("🔒 Checksum verified.")
	}

	fmt.Println("📦 Extracting update...")
	newExePath := exePath + ".new"
	if strings.HasSuffix(archivePath, ".zip") {
		err = extractZip(archivePath, newExePath)
	} else {
		err = extractTarGz(archivePath, newExePath)
	}
	os.Remove(archivePath)
	if err != nil {
		fmt.Printf("❌ Extraction failed: %v\n", err)
		os.Remove(newExePath)
		return
	}
	fmt.Println("✅ Update downloaded and extracted!")

	if osName == "windows" {
		// A running .exe cannot be overwritten, but it can be renamed.
		oldExePath := exePath + ".old"
		os.Remove(oldExePath)
		if err := os.Rename(exePath, oldExePath); err != nil {
			fmt.Printf("❌ Could not rename current executable: %v\n", err)
			fmt.Println("   Please close other instances of tg-dlp or run as Administrator.")
			os.Remove(newExePath)
			return
		}
		if err := os.Rename(newExePath, exePath); err != nil {
			fmt.Printf("❌ Could not rename new executable: %v\n", err)
			_ = os.Rename(oldExePath, exePath)
			return
		}
		fmt.Printf("\n\033[32m✅ Update applied successfully!\033[0m\n")
		fmt.Println("   Please run your command again.")
		os.Exit(0)
	}

	if err := os.Chmod(newExePath, 0o755); err != nil {
		fmt.Printf("❌ Could not make the new executable runnable: %v\n", err)
		os.Remove(newExePath)
		return
	}
	if err := os.Rename(newExePath, exePath); err != nil {
		fmt.Printf("❌ Could not replace executable: %v\n", err)
		fmt.Println("   Try running with sudo or manually replace the file.")
		os.Remove(newExePath)
		return
	}
	fmt.Println("✅ Update applied successfully! Please restart the program.")
}

// extractZip က ZIP ဖိုင်ထဲက .exe ကို ဖြည့်ထုတ်ပေးပါတယ်
func extractZip(zipPath, dest string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer r.Close()

	targetExeName := "tg-dlp.exe"
	if runtime.GOOS != "windows" {
		targetExeName = "tg-dlp"
	}

	// တိကျတဲ့ နာမည်ကို ရှာမယ်
	for _, f := range r.File {
		if f.Name == targetExeName || strings.HasSuffix(f.Name, "/"+targetExeName) {
			rc, err := f.Open()
			if err != nil {
				return err
			}
			defer rc.Close()

			outFile, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, f.Mode())
			if err != nil {
				return err
			}
			defer outFile.Close()

			_, err = io.Copy(outFile, rc)
			return err
		}
	}

	// မတွေ့ဘူးဆိုရင် .exe နဲ့ ဆုံးတဲ့ ပထမဆုံးဖိုင်ကို ယူမယ်
	for _, f := range r.File {
		if strings.HasSuffix(strings.ToLower(f.Name), ".exe") && runtime.GOOS == "windows" {
			rc, err := f.Open()
			if err != nil {
				return err
			}
			defer rc.Close()

			outFile, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, f.Mode())
			if err != nil {
				return err
			}
			defer outFile.Close()

			_, err = io.Copy(outFile, rc)
			return err
		}
	}
	return fmt.Errorf("no executable found inside the zip")
}

// extractTarGz က .tar.gz ဖိုင်ထဲက executable ကို ဖြည့်ထုတ်ပေးပါတယ် (Linux/macOS)
func extractTarGz(tarGzPath, dest string) error {
	f, err := os.Open(tarGzPath)
	if err != nil {
		return err
	}
	defer f.Close()

	gzr, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)

	targetExeName := "tg-dlp"

	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}

		if header.Name == targetExeName || strings.HasSuffix(header.Name, "/"+targetExeName) {
			outFile, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, os.FileMode(header.Mode))
			if err != nil {
				return err
			}
			defer outFile.Close()

			_, err = io.Copy(outFile, tr)
			return err
		}
	}
	return fmt.Errorf("no executable found inside the tar.gz")
}
