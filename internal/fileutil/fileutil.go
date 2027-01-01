// Package fileutil has small file helpers shared by slipd and slip-agent.
package fileutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

// WriteAtomic writes data to path so that readers see either the old file or
// the complete new one, never a partial write. The file gets permission perm.
func WriteAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once renamed

	// Best effort: Windows honors only the read-only bit, and the file stays
	// private there through the directory's ACL.
	_ = tmp.Chmod(perm)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	if err := replace(tmpName, path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}

// replace renames a file over another.
func replace(from, to string) error {
	return whileBusy(func() error { return os.Rename(from, to) })
}

// ReadFile is os.ReadFile for a file that WriteAtomic may replace meanwhile.
func ReadFile(path string) (data []byte, err error) {
	err = whileBusy(func() error { data, err = os.ReadFile(path); return err })
	return data, err
}

// whileBusy does something with a file again while Windows refuses it because
// somebody else has the file open, which is over in a moment when they only
// read or replace it. Other systems do not mind.
func whileBusy(do func() error) error {
	const accessDenied, sharingViolation = syscall.Errno(5), syscall.Errno(32)
	err := do()
	for range 50 {
		if err == nil || runtime.GOOS != "windows" || !errors.Is(err, accessDenied) && !errors.Is(err, sharingViolation) {
			break
		}
		time.Sleep(10 * time.Millisecond)
		err = do()
	}
	return err
}
