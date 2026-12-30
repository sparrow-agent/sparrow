package desktop

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
)

const rotateBytes = 2 << 20

type LogInfo struct {
	Directory, Warning string
}

// StartLogging runs before App.Run. Restore the default logger before draining
// the queue so a late plugin message cannot send on a closed channel.
func StartLogging() (LogInfo, func()) {
	if !mygo.App.IsPackaged() || mygo.IsDev() {
		return LogInfo{}, func() {}
	}
	dir, err := mygo.App.Path(mygo.PathLogs)
	if err == nil && dir != "" {
		if stop, err := startLog(dir); err == nil {
			return LogInfo{Directory: dir}, stop
		}
	}
	return LogInfo{Warning: "文件日志不可写，请检查日志目录权限。"}, func() {}
}

func startLog(dir string) (func(), error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "sparrow.log")
	for _, name := range []string{path + ".old", path} {
		st, err := os.Lstat(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !st.Mode().IsRegular() {
			return nil, fmt.Errorf("invalid log file")
		}
		if err := os.Chmod(name, 0600); err != nil {
			return nil, err
		}
		if name == path && st.Size() > rotateBytes {
			if err := os.Rename(path, path+".old"); err != nil {
				return nil, err
			}
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	queue := make(eventLog, 128)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer f.Close()
		for entry := range queue {
			fmt.Fprintln(f, entry)
		}
	}()
	out, flags, prefix := log.Writer(), log.Flags(), log.Prefix()
	log.SetOutput(queue)
	log.SetFlags(0)
	log.SetPrefix("")
	return func() {
		log.SetOutput(out)
		log.SetFlags(flags)
		log.SetPrefix(prefix)
		close(queue)
		<-done
	}, nil
}

type eventLog chan string

// Only exact application events may reach disk. Framework and SDK logs may
// contain arbitrary user data, even in wrapped errors or continuation lines.
func (q eventLog) Write(p []byte) (int, error) {
	event := strings.TrimSuffix(string(p), "\n")
	switch event {
	case "desktop start", "shell environment unavailable", "config load failed", "preferences load failed", "runner shutdown failed",
		"update check failed", "update verification failed", "update installed", "update rolled back",
		"sessions initialization failed", "trust initialization failed", "settings initialization failed", "runner initialization failed", "projects initialization failed", "desktop run failed":
	default:
		event = "unclassified diagnostic"
	}
	select {
	case q <- time.Now().Format(time.RFC3339) + " " + event:
	default:
	}
	return len(p), nil
}
