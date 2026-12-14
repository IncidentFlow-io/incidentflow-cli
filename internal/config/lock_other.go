//go:build !unix

package config

import (
	"errors"
	"io/fs"
	"os"
	"time"
)

// staleLock is how long a lock file may outlive a crashed process.
const staleLock = time.Minute

func tryLock(path string) (release func(), ok bool, err error) {
	path += ".held"
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, fs.ErrExist) {
		if fi, serr := os.Stat(path); serr == nil && time.Since(fi.ModTime()) > staleLock {
			_ = os.Remove(path)
		}
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	_ = f.Close()
	return func() { _ = os.Remove(path) }, true, nil
}
