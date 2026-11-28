package debug

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

var (
	mu     sync.Mutex
	writer *os.File
)

func Init() {
	if os.Getenv("RDTUI_DEBUG") == "" {
		return
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "debug: user cache unavailable: %v\n", err)
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if writer != nil {
		return
	}
	writer, err = openLog(filepath.Join(cache, "rdtui"))
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "debug: cannot open log: %v\n", err)
	}
}

func openLog(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return openPlatformLog(dir)
}

func Log(format string, args ...any) {
	mu.Lock()
	defer mu.Unlock()
	if writer == nil {
		return
	}
	ts := time.Now().Format("15:04:05.000")
	// Debug output is best-effort and must not interrupt the application.
	_, _ = fmt.Fprintf(writer, "[%s] %s\n", ts, fmt.Sprintf(format, args...))
}
