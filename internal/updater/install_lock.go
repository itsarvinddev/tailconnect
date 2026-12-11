package updater

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// The file is deliberately persistent. Unlinking a held lock would let another
// process lock a new inode at the same path. Only the kernel-held lease denotes
// ownership, and the kernel releases it if its process crashes or is killed.
type installLock struct {
	file *os.File
	once sync.Once
	err  error
}

func acquireInstallLock(installDir string) (*installLock, error) {
	name := filepath.Join(installDir, ".tailassist-update-lock")
	if info, err := os.Lstat(name); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("update lock must be a regular file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	file, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, errors.New("update lock must be a regular file")
	}
	current, err := os.Lstat(name)
	if err != nil || !os.SameFile(info, current) || !current.Mode().IsRegular() {
		file.Close()
		return nil, errors.New("update lock path changed")
	}
	if err := lockInstallFile(file); err != nil {
		file.Close()
		return nil, err
	}
	current, err = os.Lstat(name)
	if err != nil || !os.SameFile(info, current) || !current.Mode().IsRegular() {
		_ = unlockInstallFile(file)
		file.Close()
		return nil, errors.New("update lock path changed")
	}
	return &installLock{file: file}, nil
}

func (l *installLock) Close() error {
	if l == nil {
		return nil
	}
	l.once.Do(func() { l.err = errors.Join(unlockInstallFile(l.file), l.file.Close()) })
	return l.err
}

func (l *installLock) claim(nonce string) error {
	if !isValidSHA256Hex(nonce) {
		return errors.New("invalid update lock nonce")
	}
	if err := l.file.Truncate(0); err != nil {
		return err
	}
	if _, err := l.file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := io.WriteString(l.file, nonce); err != nil {
		return err
	}
	return l.file.Sync()
}

func (l *installLock) matches(nonce string) error {
	if _, err := l.file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(l.file, 65))
	if err != nil {
		return err
	}
	if string(raw) != nonce {
		return errors.New("update installation lock does not match plan")
	}
	return nil
}

func acquireHelperInstallLock(ctx context.Context, installDir string) (*installLock, error) {
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		lease, err := acquireInstallLock(installDir)
		if !errors.Is(err, ErrApplyBusy) {
			return lease, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return nil, ErrApplyBusy
		case <-ticker.C:
		}
	}
}
