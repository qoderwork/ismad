//go:build windows

package daemon

import (
	"fmt"
	"os"
	"sync"
)

var winLocks sync.Map

type instanceLock struct {
	path string
}

func acquireLock(path string) (*instanceLock, error) {
	if _, loaded := winLocks.LoadOrStore(path, true); loaded {
		return nil, errLockHeld
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		f, err := os.Create(path)
		if err != nil {
			winLocks.Delete(path)
			return nil, fmt.Errorf("create lock file: %w", err)
		}
		_ = f.Close()
	}
	return &instanceLock{path: path}, nil
}

func (l *instanceLock) release() {
	if l != nil {
		winLocks.Delete(l.path)
	}
}
