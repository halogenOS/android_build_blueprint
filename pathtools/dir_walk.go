// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package pathtools

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// dirWalk reads the directories that one glob visits through listings that
// read each directory once. The type of each entry comes from the listing of
// its directory, so only symbolic links need a stat of their own.
// Directories that do not depend on each other are read at the same time.
type dirWalk struct {
	follow   ShouldFollowSymlinks
	listings *DirListings
}

// maxDirDepth is the depth below the start of a recursive pattern at which a
// walk gives up, as only a loop of symbolic links leads that deep.
const maxDirDepth = 255

// readSlots bounds the extra goroutines that read from a file system to the
// number of reads that it runs at once. A goroutine bound is needed even where
// the file system bounds its reads itself: without one, a walk through a loop
// of symbolic links would start goroutines faster than they end at the depth
// limit. A caller that finds no free slot runs the read itself, so
// callers never wait for a slot.
type readSlots chan struct{}

func newReadSlots(fsys FileSystem) readSlots {
	return make(readSlots, fsys.concurrentReads())
}

// goOrRun runs run on a new goroutine counted by wg while a slot is free, and
// on the calling goroutine otherwise.
func (s readSlots) goOrRun(wg *sync.WaitGroup, run func()) {
	select {
	case s <- struct{}{}:
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-s }()
			run()
		}()
	default:
		run()
	}
}

func newDirWalk(listings *DirListings, follow ShouldFollowSymlinks) *dirWalk {
	return &dirWalk{follow: follow, listings: listings}
}

// fsys is the file system from which the walk reads.
func (w *dirWalk) fsys() FileSystem {
	return w.listings.fsys
}

// readDirs reads the directories among names at the same time, so that
// matching in each of them afterwards waits for nothing. Names whose type the
// walk does not know yet are left to the matching.
func (w *dirWalk) readDirs(names []string) {
	var wg sync.WaitGroup
	for _, name := range names {
		if w.listings.started(name) {
			continue
		}
		if mode, known := w.knownType(name); known && mode.IsDir() {
			w.listings.slots.goOrRun(&wg, func() { w.listings.read(name) })
		}
	}
	wg.Wait()
}

// knownType returns the type of name from the listing of its parent
// directory, when a glob read that directory already.
func (w *dirWalk) knownType(name string) (fs.FileMode, bool) {
	dir, file := quickSplit(name)
	listing, read := w.listings.loadedListing(dir)
	if !read || listing.err != nil {
		return 0, false
	}
	i, listed := slices.BinarySearchFunc(listing.entries, file, func(entry dirEntry, name string) int {
		return strings.Compare(entry.name, name)
	})
	if !listed {
		return 0, false
	}
	return listing.entries[i].mode, true
}

// isDir is FileSystem.IsDir for name, which follows symbolic links.
func (w *dirWalk) isDir(name string) (bool, error) {
	if mode, known := w.knownType(name); known && mode&fs.ModeSymlink == 0 {
		return mode.IsDir(), nil
	}
	return w.fsys().IsDir(name)
}

// matchIsDir returns whether a match of the glob is a directory. A symbolic
// link counts by its target when the walk follows links, and a dangling link
// is no directory.
func (w *dirWalk) matchIsDir(name string) (bool, error) {
	if mode, known := w.knownType(name); known && (mode&fs.ModeSymlink == 0 || w.follow == DontFollowSymlinks) {
		return mode.IsDir(), nil
	}
	if w.follow == DontFollowSymlinks {
		info, err := w.fsys().Lstat(name)
		if err != nil {
			return false, err
		}
		return info.IsDir(), nil
	}
	info, err := w.fsys().Stat(name)
	if os.IsNotExist(err) {
		info, err = w.fsys().Lstat(name)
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
	info, err := w.fsys().Stat(name)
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
	for _, entry := range w.listings.read(dir).entries {
		if matched, _ := filepath.Match(pattern, entry.name); matched {
			matches = append(matches, filepath.Join(dir, entry.name))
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
	walk := treeWalk{dirWalk: w}
	root := &dirTree{path: name}
	walk.visit(root, nil)
	walk.wg.Wait()
	return root.appendDirs(nil)
}

// dirTree is a directory below a recursive pattern with the directories
// inside it in name order, or the error that stops a walk there.
type dirTree struct {
	path    string
	subdirs []*dirTree
	err     error
}

// appendDirs appends the directories of the tree in the order in which a
// walk of one directory after the other visits them, or returns the first
// error that such a walk meets.
func (t *dirTree) appendDirs(dirs []string) ([]string, error) {
	if t.err != nil {
		return nil, t.err
	}
	dirs = append(dirs, t.path)
	for _, subdir := range t.subdirs {
		var err error
		if dirs, err = subdir.appendDirs(dirs); err != nil {
			return nil, err
		}
	}
	return dirs, nil
}

// treeWalk reads a tree of directories, the directories inside each one at
// the same time. A directory is numbered by the indexes of the directories
// on its path from the root, which sort in the order in which a walk of one
// directory after the other visits them. That walk stops at the first
// directory that fails, so directories after the first failure found so far
// are left unread: their trees are left empty, and appendDirs skips them.
type treeWalk struct {
	*dirWalk
	wg           sync.WaitGroup
	firstFailure atomic.Pointer[[]int]
}

func (t *treeWalk) visit(tree *dirTree, position []int) {
	if failure := t.firstFailure.Load(); failure != nil && slices.Compare(position, *failure) > 0 {
		return
	}
	if len(position) >= maxDirDepth {
		t.fail(tree, position, fmt.Errorf("too many symlinks"))
		return
	}
	listing := t.listings.read(tree.path)
	if listing.err != nil {
		t.fail(tree, position, listing.err)
		return
	}
	for _, entry := range listing.entries {
		path := filepath.Join(tree.path, entry.name)
		if entry.name[0] != '.' && t.entryIsDir(path, entry.mode) {
			tree.subdirs = append(tree.subdirs, &dirTree{path: path})
		}
	}
	for i, subdir := range tree.subdirs {
		subdirPosition := append(slices.Clip(position), i)
		t.listings.slots.goOrRun(&t.wg, func() { t.visit(subdir, subdirPosition) })
	}
}

func (t *treeWalk) fail(tree *dirTree, position []int, err error) {
	tree.err = err
	for {
		failure := t.firstFailure.Load()
		if failure != nil && slices.Compare(*failure, position) < 0 {
			return
		}
		if t.firstFailure.CompareAndSwap(failure, &position) {
			return
		}
	}
}
