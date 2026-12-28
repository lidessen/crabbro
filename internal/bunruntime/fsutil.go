package bunruntime

import (
	"os"
	"path/filepath"
	"strings"
)

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func pruneEmptyDirs(dir, stop string) {
	stop = filepath.Clean(stop)
	dir = filepath.Clean(dir)
	prefix := stop + string(os.PathSeparator)
	for dir != stop && strings.HasPrefix(dir, prefix) {
		if err := os.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
