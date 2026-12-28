// Package volumecopy copies the files of one mounted volume to another.
package volumecopy

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// Install puts the running program into a directory, for containers of other images to run.
func Install(dir string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	in, err := os.Open(self)
	if err != nil {
		return err
	}
	defer in.Close()
	to := filepath.Join(dir, filepath.Base(self))
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(to, 0o755) // whatever the umask is
}

// Copy copies the directories, files and symlinks below from into the directory to, with their modes and
// modification times. Files that disappear meanwhile are skipped, because the volume may be in use. It
// replaces files that a failed earlier run left behind.
func Copy(from, to string) error {
	src, err := os.OpenRoot(from)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenRoot(to)
	if err != nil {
		return err
	}
	defer dst.Close()

	type dir struct {
		name string
		info fs.FileInfo
	}
	var dirs []dir
	err = fs.WalkDir(src.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		// The root directory of an ext4 volume holds a lost+found that only root may read.
		if name == "lost+found" && d != nil && d.IsDir() {
			return fs.SkipDir
		}
		if err != nil {
			return ignoreGone(name, err)
		}
		if name == "." {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return ignoreGone(name, err)
		}
		switch {
		case d.IsDir():
			if err := dst.Mkdir(name, 0o700); errors.Is(err, fs.ErrExist) {
				existing, statErr := dst.Lstat(name)
				if statErr != nil {
					return statErr
				}
				if !existing.IsDir() {
					if err := dst.Remove(name); err != nil {
						return err
					}
					if err := dst.Mkdir(name, 0o700); err != nil {
						return err
					}
				}
			} else if err != nil {
				return err
			}
			dirs = append(dirs, dir{name, info})
			return dst.Chmod(name, info.Mode()|0o700)
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := src.Readlink(name)
			if err != nil {
				return ignoreGone(name, err)
			}
			if err := removeOld(dst, name); err != nil {
				return err
			}
			return dst.Symlink(target, name)
		case info.Mode().IsRegular():
			return ignoreGone(name, copyFile(src, dst, name, info))
		}
		return nil // sockets, pipes and devices
	})
	if err != nil {
		return err
	}
	// Children first: writing into a directory changes its time, and its mode may forbid writing.
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		if err := dst.Chtimes(d.name, d.info.ModTime(), d.info.ModTime()); err != nil {
			return err
		}
		if err := dst.Chmod(d.name, d.info.Mode()); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(src, dst *os.Root, name string, info fs.FileInfo) error {
	in, err := src.Open(name)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := removeOld(dst, name); err != nil {
		return err
	}
	out, err := dst.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := dst.Chtimes(name, info.ModTime(), info.ModTime()); err != nil {
		return err
	}
	return dst.Chmod(name, info.Mode())
}

func removeOld(dst *os.Root, name string) error {
	return dst.RemoveAll(name)
}

func ignoreGone(name string, err error) error {
	if name != "." && errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
