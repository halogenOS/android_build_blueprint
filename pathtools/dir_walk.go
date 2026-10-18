// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package pathtools

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// dirWalk reads the directories that one glob visits. Each directory is read
// once, and the type of each entry comes from that read, so only symbolic
// links need a stat of their own.
type dirWalk struct {
	fsys     FileSystem
	follow   ShouldFollowSymlinks
	listings map[string]dirListing
}

// dirListing is one read of a directory: its entries in name order, the type
// of each entry by name, or the error of the read.
type dirListing struct {
	entries []fs.DirEntry
	types   map[string]fs.FileMode
	err     error
}

func newDirWalk(fsys FileSystem, follow ShouldFollowSymlinks) *dirWalk {
	return &dirWalk{fsys: fsys, follow: follow, listings: make(map[string]dirListing)}
}

func (w *dirWalk) read(dir string) dirListing {
	if listing, read := w.listings[dir]; read {
		return listing
	}
	entries, err := w.fsys.readDir(dir)
	listing := dirListing{entries: entries, types: make(map[string]fs.FileMode, len(entries)), err: err}
	for _, entry := range entries {
		listing.types[entry.Name()] = entry.Type()
	}
	w.listings[dir] = listing
	return listing
}

// knownType returns the type of name from the read of its parent directory,
// when this walk read that directory.
func (w *dirWalk) knownType(name string) (fs.FileMode, bool) {
	dir, file := quickSplit(name)
	listing, read := w.listings[dir]
	if !read || listing.err != nil {
		return 0, false
	}
	mode, listed := listing.types[file]
	return mode, listed
}

// isDir is FileSystem.IsDir for name, which follows symbolic links.
func (w *dirWalk) isDir(name string) (bool, error) {
	if mode, known := w.knownType(name); known && mode&fs.ModeSymlink == 0 {
		return mode.IsDir(), nil
	}
	return w.fsys.IsDir(name)
}

// matchIsDir returns whether a match of the glob is a directory. A symbolic
// link counts by its target when the walk follows links, and a dangling link
// is no directory.
func (w *dirWalk) matchIsDir(name string) (bool, error) {
	if mode, known := w.knownType(name); known && (mode&fs.ModeSymlink == 0 || w.follow == DontFollowSymlinks) {
		return mode.IsDir(), nil
	}
	if w.follow == DontFollowSymlinks {
		info, err := w.fsys.Lstat(name)
		if err != nil {
			return false, err
		}
		return info.IsDir(), nil
	}
	info, err := w.fsys.Stat(name)
	if os.IsNotExist(err) {
		info, err = w.fsys.Lstat(name)
	}
	if err != nil {
		return false, err
	}
	return info.IsDir(), nil
}

// entryIsDir returns whether an entry of a read directory leads to a
// directory, following a symbolic link only when the walk follows links. A
// link whose target cannot be read leads nowhere.
func (w *dirWalk) entryIsDir(name string, mode fs.FileMode) bool {
	if mode&fs.ModeSymlink == 0 {
		return mode.IsDir()
	}
	if w.follow == DontFollowSymlinks {
		return false
	}
	info, err := w.fsys.Stat(name)
	return err == nil && info.IsDir()
}

// matchIn returns the entries of directory dir whose names match pattern,
// as filepath.Glob does for a pattern without a separator. A directory that
// cannot be read has no matches.
func (w *dirWalk) matchIn(dir, pattern string) ([]string, error) {
	if _, err := filepath.Match(pattern, ""); err != nil {
		return nil, err
	}
	var matches []string
	for _, entry := range w.read(dir).entries {
		if matched, _ := filepath.Match(pattern, entry.Name()); matched {
			matches = append(matches, filepath.Join(dir, entry.Name()))
		}
	}
	return matches, nil
}

// dirsBelow returns name and every directory below it, each before the
// directories inside it, leaving out names that start with a dot.
func (w *dirWalk) dirsBelow(name string) ([]string, error) {
	name = filepath.Clean(name)
	if isDir, err := w.isDir(name); err != nil || !isDir {
		return nil, err
	}
	return w.appendDirsBelow([]string{name}, name, 1)
}

func (w *dirWalk) appendDirsBelow(dirs []string, dir string, depth int) ([]string, error) {
	if depth > 255 {
		return nil, fmt.Errorf("too many symlinks")
	}
	listing := w.read(dir)
	if listing.err != nil {
		return nil, listing.err
	}
	for _, entry := range listing.entries {
		if entry.Name()[0] == '.' {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if !w.entryIsDir(path, entry.Type()) {
			continue
		}
		var err error
		if dirs, err = w.appendDirsBelow(append(dirs, path), path, depth+1); err != nil {
			return nil, err
		}
	}
	return dirs, nil
}
