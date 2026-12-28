package volumecopy

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCopy(t *testing.T) {
	from, to := t.TempDir(), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	must(os.MkdirAll(filepath.Join(from, "a", "b"), 0o755))
	must(os.WriteFile(filepath.Join(from, "a", "b", "run.sh"), []byte("new"), 0o750))
	must(os.WriteFile(filepath.Join(from, "a", "readonly"), []byte("r"), 0o440))
	must(os.Symlink("b/run.sh", filepath.Join(from, "a", "link")))
	must(os.Symlink("/etc/passwd", filepath.Join(from, "outside")))
	must(os.Mkdir(filepath.Join(from, "lost+found"), 0))
	must(os.Chtimes(filepath.Join(from, "a", "b", "run.sh"), old, old))
	must(os.Chtimes(filepath.Join(from, "a", "b"), old, old))
	must(os.Chmod(filepath.Join(from, "a", "b"), 0o555))
	t.Cleanup(func() {
		for _, root := range []string{from, to} {
			_ = os.Chmod(filepath.Join(root, "a", "b"), 0o755)
		}
	})

	// Twice: the second run meets everything the first one wrote, read-only files and directories included.
	for range 2 {
		must(Copy(from, to))
	}

	got, err := os.ReadFile(filepath.Join(to, "a", "link"))
	if err != nil || string(got) != "new" {
		t.Fatalf("read through the copied link: %q, %v", got, err)
	}
	if target, err := os.Readlink(filepath.Join(to, "outside")); err != nil || target != "/etc/passwd" {
		t.Fatalf("a link must stay a link: %q, %v", target, err)
	}
	for name, mode := range map[string]os.FileMode{"a/b/run.sh": 0o750, "a/readonly": 0o440, "a/b": 0o555} {
		info, err := os.Stat(filepath.Join(to, name))
		must(err)
		if info.Mode().Perm() != mode {
			t.Errorf("%s has mode %v, want %v", name, info.Mode().Perm(), mode)
		}
		if name != "a/readonly" && !info.ModTime().Equal(old) {
			t.Errorf("%s has time %v, want %v", name, info.ModTime(), old)
		}
	}
	if _, err := os.Lstat(filepath.Join(to, "lost+found")); !os.IsNotExist(err) {
		t.Errorf("lost+found must not be copied: %v", err)
	}
}

func TestCopyReportsUnreadableFiles(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	from := t.TempDir()
	if err := os.WriteFile(filepath.Join(from, "secret"), []byte("x"), 0); err != nil {
		t.Fatal(err)
	}
	if err := Copy(from, t.TempDir()); err == nil {
		t.Fatal("a file that cannot be read must fail the copy")
	}
}

func TestCopyReplacesTypeConflictsOnRetry(t *testing.T) {
	from, to := t.TempDir(), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// First run: "flip" is a file and "flop" is a non-empty directory.
	must(os.WriteFile(filepath.Join(from, "flip"), []byte("file"), 0o644))
	must(os.MkdirAll(filepath.Join(from, "flop", "sub"), 0o755))
	must(os.WriteFile(filepath.Join(from, "flop", "sub", "item"), []byte("v1"), 0o644))
	must(Copy(from, to))

	// Baseline swaps both types before a retry.
	must(os.Remove(filepath.Join(from, "flip")))
	must(os.MkdirAll(filepath.Join(from, "flip"), 0o755))
	must(os.WriteFile(filepath.Join(from, "flip", "child"), []byte("dir"), 0o644))
	must(os.RemoveAll(filepath.Join(from, "flop")))
	must(os.WriteFile(filepath.Join(from, "flop"), []byte("now-file"), 0o644))

	must(Copy(from, to))

	if got, err := os.ReadFile(filepath.Join(to, "flip", "child")); err != nil || string(got) != "dir" {
		t.Fatalf("expected file replaced by dir: %q, %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(to, "flop")); err != nil || string(got) != "now-file" {
		t.Fatalf("expected dir replaced by file: %q, %v", got, err)
	}
}

func TestCopyNonDirLostAndFoundDoesNotSkipSiblings(t *testing.T) {
	from, to := t.TempDir(), t.TempDir()
	for name, body := range map[string]string{"lost+found": "file", "zzz": "keep"} {
		if err := os.WriteFile(filepath.Join(from, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := Copy(from, to); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(to, "zzz")); err != nil || string(got) != "keep" {
		t.Fatalf("sibling after non-dir lost+found must be copied: %q, %v", got, err)
	}
}

func TestInstall(t *testing.T) {
	dir := t.TempDir()
	if err := Install(dir); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, filepath.Base(os.Args[0])))
	if err != nil || info.Mode().Perm() != 0o755 || info.Size() == 0 {
		t.Fatalf("got %v, %v", info, err)
	}
}
