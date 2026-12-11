package hunt

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ReadRegularCorpusFile reads path only when it is a non-symlink regular file.
// Hunt harnesses get the persistent corpus RW-bound; they must not plant
// symlinks that host-side collectors resolve into .env / secret paths.
// CorpusPathConfined reports whether path resolves under root after EvalSymlinks
// (blocks intermediate directory symlinks, not only final-component links).
func CorpusPathConfined(root, path string) bool {
	return corpusPathConfined(root, path)
}

func corpusPathConfined(root, path string) bool {
	root = strings.TrimSpace(root)
	path = strings.TrimSpace(path)
	if root == "" || path == "" {
		return false
	}
	absRoot, err := filepath.Abs(filepath.Clean(root))
	if err != nil {
		return false
	}
	// Resolve the root too: it is host-chosen, and a legit symlink in its path
	// (macOS /tmp → /private/tmp, a symlinked home or data disk) would otherwise put
	// every resolved child "outside" and silently empty the corpus.
	if rr, rerr := filepath.EvalSymlinks(absRoot); rerr == nil {
		absRoot = rr
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		dirRes, derr := filepath.EvalSymlinks(filepath.Dir(path))
		if derr != nil {
			return false
		}
		resolved = filepath.Join(dirRes, filepath.Base(path))
	}
	absPath, err := filepath.Abs(filepath.Clean(resolved))
	if err != nil {
		return false
	}
	return pathUnderRoot(absRoot, absPath)
}

func ReadRegularCorpusFile(path string, maxSize int64) ([]byte, error) {
	// No caller-chosen root: the parent directory is the only directory opened,
	// and only its final local name is read. Callers that have a corpus root
	// must use ReadRegularCorpusFileUnder so ".." cannot be cleaned into it.
	return ReadRegularCorpusFileUnder(filepath.Dir(path), path, maxSize)
}

// ReadRegularCorpusFileUnder is like ReadRegularCorpusFile but rejects paths that
// resolve outside root (harness-planted directory symlinks in RW corpus binds).
func ReadRegularCorpusFileUnder(root, path string, maxSize int64) ([]byte, error) {
	if root == "" || !corpusPathConfined(root, path) {
		return nil, fmt.Errorf("hunt corpus: path escapes root: %s", path)
	}
	// Open through a rooted directory so a caller-supplied path cannot escape
	// into an absolute location. O_NOFOLLOW closes the swap-to-symlink race.
	f, err := openCorpusNoFollow(root, path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("hunt corpus: refuse non-regular %s", path)
	}
	if info.Size() <= 0 {
		return nil, fmt.Errorf("hunt corpus: empty %s", path)
	}
	if maxSize > 0 && info.Size() > maxSize {
		return nil, fmt.Errorf("hunt corpus: oversized %s", path)
	}
	if maxSize > 0 {
		return io.ReadAll(io.LimitReader(f, maxSize))
	}
	return io.ReadAll(f)
}

// isRegularCorpusFile reports whether path is a regular file (no symlink follow).
func isRegularCorpusFile(path string) (os.FileInfo, bool) {
	return isRegularCorpusFileUnder(filepath.Dir(path), path)
}

func isRegularCorpusFileUnder(root, path string) (os.FileInfo, bool) {
	if root == "" || !corpusPathConfined(root, path) {
		return nil, false
	}
	info, err := lstatCorpus(root, path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	return info, true
}

// openCorpusNoFollow opens path for reading without following the final
// component. The name that reaches the filesystem is a local relative path
// under a directory root, never the caller string itself.
func openCorpusNoFollow(root, path string) (*os.File, error) {
	dir, name, err := corpusLocal(root, path)
	if err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	// O_NONBLOCK so a harness-planted fifo cannot stall the wall before the
	// regular-file check below the open.
	return r.OpenFile(name, os.O_RDONLY|oNoFollow|oNonblock, 0)
}

func lstatCorpus(root, path string) (os.FileInfo, error) {
	dir, name, err := corpusLocal(root, path)
	if err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return r.Lstat(name)
}

// corpusLocal splits a corpus path into a directory root and a local relative
// name. filepath.IsLocal rejects empty, absolute, and ".." names, so the
// opened file stays inside that directory.
func corpusLocal(root, path string) (dir, name string, err error) {
	dir = filepath.Clean(strings.TrimSpace(root))
	if dir == "" || dir == "." {
		return "", "", fmt.Errorf("hunt corpus: root required")
	}
	path = filepath.Clean(strings.TrimSpace(path))
	if path == "" || path == "." {
		return "", "", fmt.Errorf("hunt corpus: empty path")
	}
	rel, rerr := filepath.Rel(dir, path)
	if rerr != nil {
		return "", "", rerr
	}
	// A ".." prefix is the barrier that stops a cleaned path leaving root.
	// filepath.IsLocal also rejects absolute names and empty ones.
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || !filepath.IsLocal(rel) {
		return "", "", fmt.Errorf("hunt corpus: path escapes root: %s", path)
	}
	return dir, rel, nil
}
