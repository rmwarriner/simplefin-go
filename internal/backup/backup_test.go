package backup

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSaveRestorePrune(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "books")
	main := filepath.Join(root, "main.journal")
	inc := filepath.Join(root, "imports", "2026.journal")
	outside := filepath.Join(dir, "elsewhere", "other.journal")
	newFile := filepath.Join(root, "new.journal")
	for f, c := range map[string]string{main: "main v1\n", inc: "inc v1\n", outside: "out v1\n"} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 8, 15, 30, 0, 0, time.UTC)
	s := &Store{Dir: filepath.Join(dir, "backups"), Root: root, Keep: 3, Now: func() time.Time { return now }}

	saved, err := s.Save("simplefin-go sync", []string{main, inc, outside, newFile})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(saved) != "20261208-153000" {
		t.Errorf("run folder %s", saved)
	}
	for _, rel := range []string{"main.journal", filepath.Join("imports", "2026.journal")} {
		if _, err := os.Stat(filepath.Join(saved, "files", rel)); err != nil {
			t.Errorf("missing %s: %v", rel, err)
		}
	}

	// The write happens: files change and one is created.
	_ = os.WriteFile(main, []byte("main v2\n"), 0o644)
	_ = os.WriteFile(outside, []byte("out v2\n"), 0o644)
	_ = os.WriteFile(newFile, []byte("new\n"), 0o644)

	// Same second: a distinct folder.
	again, err := s.Save("x", []string{main})
	if err != nil || again == saved {
		t.Fatalf("second save %s (%v) should differ from %s", again, err, saved)
	}

	runs, _ := s.List()
	if len(runs) != 2 || runs[0].ID != filepath.Base(again) {
		t.Fatalf("list: %+v", runs)
	}
	r, err := s.Get(filepath.Base(saved))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Restore(r); err != nil {
		t.Fatal(err)
	}
	for f, want := range map[string]string{main: "main v1\n", inc: "inc v1\n", outside: "out v1\n"} {
		if b, _ := os.ReadFile(f); string(b) != want {
			t.Errorf("%s = %q, want %q", f, b, want)
		}
	}
	if _, err := os.Stat(newFile); !os.IsNotExist(err) {
		t.Error("a file created by the write should be removed on restore")
	}

	// Pruning keeps the newest Keep runs.
	for i := 1; i <= 4; i++ {
		now = now.Add(time.Minute)
		if _, err := s.Save("x", []string{main}); err != nil {
			t.Fatal(err)
		}
	}
	runs, _ = s.List()
	if len(runs) != 3 || !runs[0].Created.Equal(now) {
		t.Errorf("after pruning: %d runs, newest %v", len(runs), runs[0].Created)
	}

	// Keep 0: nothing saved.
	s.Keep = 0
	if p, err := s.Save("x", []string{main}); p != "" || err != nil {
		t.Errorf("backups off: %q %v", p, err)
	}
	if _, err := s.Get("../escape"); err == nil {
		t.Error("ids with path separators must be rejected")
	}
}
