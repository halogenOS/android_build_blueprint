// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package pathtools

import (
	"io/fs"
	"time"

	"github.com/google/blueprint/syncmap"
)

// DirListings reads the directories of the globs that run through it, so that
// the globs of one analysis or of one glob cache check read each directory
// once. With listings from a glob cache, it uses a cached listing instead of
// reading a directory while the directory has not changed since.
type DirListings struct {
	fsys   FileSystem
	slots  readSlots
	cached *cachedListings
	// readTime is a time in microseconds, earlier than the reading of any
	// listing here.
	readTime int64
	loaded   syncmap.SyncMap[string, dirListing]
}

// dirListing is the result of reading a directory: its entries in name order,
// or the error that reading it returned, the identity of the directory, nil
// when the file system reports none, and a time in microseconds before the
// directory was read. The entries are current while the directory has that
// identity and has not changed since that time.
type dirListing struct {
	entries  []dirEntry
	err      error
	identity *dirIdentity
	readTime int64
}

// dirEntry is an entry of a directory with its type.
type dirEntry struct {
	name string
	mode fs.FileMode
}

// NewDirListings returns listings that read every directory from fsys.
func NewDirListings(fsys FileSystem) *DirListings {
	return &DirListings{fsys: fsys, slots: newReadSlots(fsys), readTime: time.Now().UnixMicro()}
}

// useCached makes the listings use the cached ones while those are current.
// It is called before the first glob runs through the listings.
func (l *DirListings) useCached(cached *cachedListings) {
	l.cached = cached
}

// Glob is FileSystem.Glob, reading directories through these listings.
func (l *DirListings) Glob(pattern string, excludes []string, follow ShouldFollowSymlinks) (GlobResult, error) {
	return glob(l, pattern, excludes, follow)
}

// read returns the listing of dir, the cached one while it is current.
func (l *DirListings) read(dir string) dirListing {
	if listing, found := l.loaded.Load(dir); found {
		return listing
	}
	listing, _ := l.loaded.LoadOrCompute(dir, func() dirListing {
		if l.cached != nil {
			if cached, current := l.cached.current(dir); current {
				return cached
			}
		}
		return l.readFromFs(dir)
	})
	return listing
}

// started returns whether a glob started to read dir, without waiting for
// the listing.
func (l *DirListings) started(dir string) bool {
	_, started := l.loaded.Map.Load(dir)
	return started
}

// loadedListing returns the listing of dir when a glob read it already.
func (l *DirListings) loadedListing(dir string) (dirListing, bool) {
	return l.loaded.Load(dir)
}

func (l *DirListings) readFromFs(dir string) dirListing {
	entries, identity, err := l.fsys.readDir(dir)
	listing := dirListing{entries: make([]dirEntry, len(entries)), err: err, identity: identity, readTime: l.readTime}
	for i, entry := range entries {
		listing.entries[i] = dirEntry{name: entry.Name(), mode: entry.Type()}
	}
	return listing
}
