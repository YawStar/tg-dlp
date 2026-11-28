package backup

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// ZipDirectory compresses an entire directory into a single zip file.
func ZipDirectory(sourceDir, targetZip string) (retErr error) {
	absTarget, _ := filepath.Abs(targetZip)

	archive, err := os.Create(targetZip)
	if err != nil {
		return fmt.Errorf("cannot create zip file: %w", err)
	}
	defer func() {
		if cerr := archive.Close(); retErr == nil {
			retErr = cerr
		}
	}()

	zipWriter := zip.NewWriter(archive)
	// Close writes the central directory: its error must not be ignored,
	// otherwise a corrupt zip is reported as success.
	defer func() {
		if cerr := zipWriter.Close(); retErr == nil {
			retErr = cerr
		}
	}()

	baseDir := filepath.Base(sourceDir)

	return filepath.Walk(sourceDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}

		// Do not put the archive inside itself.
		if abs, _ := filepath.Abs(path); abs == absTarget {
			return nil
		}

		relPath, err := filepath.Rel(sourceDir, path)
		if err != nil {
			return err
		}

		zipPath := filepath.ToSlash(filepath.Join(baseDir, relPath)) // zip requires forward slashes
		zipFile, err := zipWriter.Create(zipPath)
		if err != nil {
			return err
		}

		fsFile, err := os.Open(path)
		if err != nil {
			return err
		}
		_, err = io.Copy(zipFile, fsFile)
		_ = fsFile.Close()
		if err != nil {
			return err
		}

		fmt.Printf("\r📦 Compressing: %s", relPath)
		return nil
	})
}