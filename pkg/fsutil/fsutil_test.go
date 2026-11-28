package fsutil

import (
	"strings"
	"os"
	"path/filepath"
	"testing"
)

func TestSanitizeFilename(t *testing.T) {
	cases := map[string]string{
		"hello/world": "hello_world",
		"a:b*c?":      "a_b_c_",
		"..":          "unnamed",
		"  .txt  ":    "txt",
	}
	for in, want := range cases {
		if got := SanitizeFilename(in); got != want {
			t.Errorf("SanitizeFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGetUniqueFilePath(t *testing.T) {
	dir := t.TempDir()

	// no collision
	p1 := GetUniqueFilePath(dir, "file.txt")
	if filepath.Base(p1) != "file.txt" {
		t.Errorf("got %q, want file.txt", filepath.Base(p1))
	}

	// create the file, then check collision
	if err := os.WriteFile(p1, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	p2 := GetUniqueFilePath(dir, "file.txt")
	if filepath.Base(p2) != "file_1.txt" {
		t.Errorf("got %q, want file_1.txt", filepath.Base(p2))
	}
}
func TestSanitizeFilenameReservedAndLong(t *testing.T) {
	if got := SanitizeFilename("CON.txt"); got != "_CON.txt" {
		t.Errorf("reserved name: got %q", got)
	}
	long := strings.Repeat("a", 400) + ".mp4"
	got := SanitizeFilename(long)
	if len(got) > 200 || !strings.HasSuffix(got, ".mp4") {
		t.Errorf("long name not truncated correctly: len=%d %q", len(got), got[len(got)-8:])
	}
}

func TestReserveUniqueIsConcurrentSafe(t *testing.T) {
	dir := t.TempDir()
	p1, rel1 := ReserveUnique(dir, "x.bin")
	defer rel1()
	p2, rel2 := ReserveUnique(dir, "x.bin")
	defer rel2()
	if p1 == p2 {
		t.Fatalf("two reservations returned the same path %q", p1)
	}
}
