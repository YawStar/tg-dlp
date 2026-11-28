package fsutil

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"
)

var unsafeFilenameChars = regexp.MustCompile(`[\\/:*?"<>|\x00-\x1F]`)

// Most filesystems limit a single file name to 255 bytes; keep room for
// the ".<id>.part" suffix and "_N" collision counters.
const maxNameBytes = 180

var windowsReserved = map[string]bool{
	"con": true, "prn": true, "aux": true, "nul": true,
	"com1": true, "com2": true, "com3": true, "com4": true, "com5": true,
	"com6": true, "com7": true, "com8": true, "com9": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true,
	"lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
}

// SanitizeFilename removes characters that are illegal on common
// filesystems, avoids Windows reserved device names and keeps the name
// under a safe length (the extension is preserved when truncating).
func SanitizeFilename(name string) string {
	cleaned := unsafeFilenameChars.ReplaceAllString(name, "_")
	cleaned = strings.Trim(cleaned, " .")
	if cleaned == "" {
		return "unnamed"
	}
	cleaned = truncateName(cleaned, maxNameBytes)

	stem := cleaned
	if i := strings.IndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	if windowsReserved[strings.ToLower(stem)] {
		cleaned = "_" + cleaned
	}
	return cleaned
}

func truncateName(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	ext := filepath.Ext(s)
	if len(ext) > 16 {
		ext = ""
	}
	base := s[:len(s)-len(ext)]
	for len(base) > limit-len(ext) {
		_, size := utf8.DecodeLastRuneInString(base)
		base = base[:len(base)-size]
	}
	base = strings.TrimRight(base, " .")
	if base == "" {
		base = "unnamed"
	}
	return base + ext
}

// GetUniqueFilePath returns a path inside dir that does not exist yet.
// It does NOT reserve the path: use ReserveUnique when several goroutines
// may pick names concurrently.
func GetUniqueFilePath(dir, filename string) string {
	ext := filepath.Ext(filename)
	base := strings.TrimSuffix(filename, ext)
	path := filepath.Join(dir, filename)
	for i := 1; pathExists(path); i++ {
		path = filepath.Join(dir, fmt.Sprintf("%s_%d%s", base, i, ext))
	}
	return path
}

func pathExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil || !os.IsNotExist(err)
}

// ---------- in-process reservations (safe for concurrent downloads) ----------

var (
	reserveMu sync.Mutex
	reserved  = map[string]struct{}{}
)

func releaseFunc(path string) func() {
	return func() {
		reserveMu.Lock()
		delete(reserved, path)
		reserveMu.Unlock()
	}
}

// ReserveUnique picks a free path (not on disk and not reserved by another
// goroutine) and reserves it until the returned release func is called.
func ReserveUnique(dir, filename string) (string, func()) {
	reserveMu.Lock()
	defer reserveMu.Unlock()

	ext := filepath.Ext(filename)
	base := strings.TrimSuffix(filename, ext)
	path := filepath.Join(dir, filename)
	for i := 1; ; i++ {
		if _, taken := reserved[path]; !taken && !pathExists(path) {
			break
		}
		path = filepath.Join(dir, fmt.Sprintf("%s_%d%s", base, i, ext))
	}
	reserved[path] = struct{}{}
	return path, releaseFunc(path)
}

// ReserveExact reserves exactly path (it may already exist on disk, e.g.
// for --overwrite). It returns false if another goroutine already holds it.
func ReserveExact(path string) (func(), bool) {
	reserveMu.Lock()
	defer reserveMu.Unlock()
	if _, taken := reserved[path]; taken {
		return nil, false
	}
	reserved[path] = struct{}{}
	return releaseFunc(path), true
}

// ReplaceFile moves src over dst. On Windows os.Rename can fail when dst
// exists, so fall back to remove + rename.
func ReplaceFile(src, dst string) error {
	err := os.Rename(src, dst)
	if err == nil {
		return nil
	}
	if _, statErr := os.Stat(dst); statErr == nil {
		if rmErr := os.Remove(dst); rmErr != nil {
			return err
		}
		return os.Rename(src, dst)
	}
	return err
}
