// Package backup keeps copies of journal files from before each write, in a
// folder outside the journal's directory: one timestamped folder per run,
// pruned to the newest N.
//
// Layout:
//
//	<dir>/20261208-153000/manifest.json
//	<dir>/20261208-153000/files/main.beancount
//	<dir>/20261208-153000/files/imports/2026.beancount
//
// Files under Root are stored by their path relative to it; others by their
// absolute path below files/_abs/.
package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const stampFormat = "20060102-150405"

// Store saves and restores backups for one profile.
type Store struct {
	Dir  string // e.g. <config dir>/backups/<profile>
	Root string // the journal's directory: paths are stored relative to it
	Keep int    // runs to keep; 0 disables backups
	Now  func() time.Time
}

// File is one backed-up file.
type File struct {
	Original string `json:"original"` // absolute path it was copied from
	Stored   string `json:"stored"`   // path inside the run's files/ folder
	Existed  bool   `json:"existed"`  // false: the write created it
}

// Run is one backup: the files as they were before one write.
type Run struct {
	ID      string    `json:"-"` // folder name
	Created time.Time `json:"created"`
	Command string    `json:"command,omitempty"`
	Files   []File    `json:"files"`
}

// Save copies files (absolute paths) into a new run and prunes old runs.
// Files that don't exist yet are recorded so a restore can remove them.
// It returns the run's folder ("" when backups are off).
func (s *Store) Save(command string, files []string) (string, error) {
	if s.Keep <= 0 || len(files) == 0 {
		return "", nil
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return "", err
	}
	// A unique folder, even for two runs in the same second.
	id := now.Format(stampFormat)
	var dir string
	for n := 1; ; n++ {
		dir = filepath.Join(s.Dir, id)
		err := os.Mkdir(dir, 0o700)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
		id = fmt.Sprintf("%s-%d", now.Format(stampFormat), n+1)
	}
	run := Run{ID: id, Created: now, Command: command}
	for _, f := range files {
		rel := s.storedPath(f)
		bf := File{Original: f, Stored: rel}
		src, err := os.Open(f)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return "", err
		default:
			bf.Existed = true
			err := copyTo(src, filepath.Join(dir, "files", rel))
			_ = src.Close()
			if err != nil {
				return "", fmt.Errorf("backing up %s: %w", f, err)
			}
		}
		run.Files = append(run.Files, bf)
	}
	b, err := json.MarshalIndent(run, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o600); err != nil {
		return "", err
	}
	slog.Info("backed up", "files", len(files), "to", dir)
	if err := s.prune(); err != nil {
		slog.Warn("could not prune old backups", "err", err)
	}
	return dir, nil
}

func (s *Store) storedPath(f string) string {
	if s.Root != "" {
		if rel, err := filepath.Rel(s.Root, f); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return rel
		}
	}
	abs := filepath.ToSlash(f)
	abs = strings.ReplaceAll(abs, ":", "") // Windows drive letters
	return filepath.Join("_abs", filepath.FromSlash(strings.TrimPrefix(abs, "/")))
}

func copyTo(src io.Reader, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, src); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// List returns the runs, newest first.
func (s *Store) List() ([]Run, error) {
	ents, err := os.ReadDir(s.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var runs []Run
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		r, err := s.Get(e.Name())
		if err != nil {
			slog.Debug("skipping unreadable backup", "id", e.Name(), "err", err)
			continue
		}
		runs = append(runs, r)
	}
	sort.Slice(runs, func(a, b int) bool {
		if !runs[a].Created.Equal(runs[b].Created) {
			return runs[a].Created.After(runs[b].Created)
		}
		return runs[a].ID > runs[b].ID
	})
	return runs, nil
}

// Get reads one run.
func (s *Store) Get(id string) (Run, error) {
	if id == "" || strings.ContainsAny(id, `/\`) || id == "." || id == ".." {
		return Run{}, fmt.Errorf("invalid backup id %q", id)
	}
	b, err := os.ReadFile(filepath.Join(s.Dir, id, "manifest.json"))
	if errors.Is(err, os.ErrNotExist) {
		return Run{}, fmt.Errorf("no backup %q (see `simplefin-go backup list`)", id)
	}
	if err != nil {
		return Run{}, err
	}
	var r Run
	if err := json.Unmarshal(b, &r); err != nil {
		return Run{}, fmt.Errorf("backup %s: %w", id, err)
	}
	r.ID = id
	return r, nil
}

// Path is the stored copy of f in run r.
func (s *Store) Path(r Run, f File) string {
	return filepath.Join(s.Dir, r.ID, "files", f.Stored)
}

// Restore puts every file of a run back: files that existed are copied back,
// files the write created are removed. Callers should Save the current state
// first so the restore can itself be undone.
func (s *Store) Restore(r Run) error {
	for _, f := range r.Files {
		if !f.Existed {
			if err := os.Remove(f.Original); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			slog.Info("removed file created after the backup", "path", f.Original)
			continue
		}
		src, err := os.Open(s.Path(r, f))
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if st, err := os.Stat(f.Original); err == nil {
			mode = st.Mode().Perm()
		}
		tmp := f.Original + ".simplefin-go.tmp"
		err = func() error {
			defer func() { _ = src.Close() }()
			if err := os.MkdirAll(filepath.Dir(f.Original), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, src); err != nil {
				_ = out.Close()
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
			return os.Rename(tmp, f.Original)
		}()
		if err != nil {
			_ = os.Remove(tmp)
			return fmt.Errorf("restoring %s: %w", f.Original, err)
		}
		slog.Info("restored", "path", f.Original)
	}
	return nil
}

// prune removes all but the newest Keep runs.
func (s *Store) prune() error {
	runs, err := s.List()
	if err != nil {
		return err
	}
	for i := s.Keep; i < len(runs); i++ {
		slog.Debug("pruning old backup", "id", runs[i].ID)
		if err := os.RemoveAll(filepath.Join(s.Dir, runs[i].ID)); err != nil {
			return err
		}
	}
	return nil
}
