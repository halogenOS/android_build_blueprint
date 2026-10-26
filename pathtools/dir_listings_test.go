// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package pathtools

import (
	"bufio"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
)

// treeGlobs are the globs that newCachedTree caches.
var treeGlobs = []struct {
	pattern  string
	excludes []string
}{
	{"**/*.java", nil},
	{"a/**/*", []string{"a/b/*"}},
	{"*/*", nil},
}

// The directories of a cached tree are older than its listings, and every
// change made by a test is newer.
var (
	treeTime  = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	globsTime = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
)

// newCachedTree creates a tree in a new directory and returns the directory,
// the results of treeGlobs over the tree, and the glob file with them.
func newCachedTree(t *testing.T) (string, []GlobResult, []byte) {
	t.Helper()
	root := t.TempDir()
	for _, file := range []string{"a/b/x.txt", "a/b/y.java", "a/c/z.java", "a/d/w.java", "e/v.java"} {
		createFile(t, root, file)
	}
	check(t, os.Symlink("a/c", filepath.Join(root, "link")))
	check(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}
		return os.Chtimes(path, treeTime, treeTime)
	}))

	listings := NewDirListings(NewOsFs(root))
	listings.readTime = globsTime.UnixMicro()
	var globs []GlobResult
	for _, treeGlob := range treeGlobs {
		result, err := listings.Glob(treeGlob.pattern, treeGlob.excludes, FollowSymlinks)
		check(t, err)
		globs = append(globs, result)
	}
	globFile := &bytes.Buffer{}
	check(t, WriteGlobFile(globFile, globs, listings))
	return root, globs, globFile.Bytes()
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func createFile(t *testing.T, root, name string) {
	t.Helper()
	path := filepath.Join(root, name)
	check(t, os.MkdirAll(filepath.Dir(path), 0777))
	check(t, os.WriteFile(path, nil, 0666))
}

func readDirs(counter *readCounter) []string {
	dirs := make([]string, 0, len(counter.reads))
	for dir := range counter.reads {
		dirs = append(dirs, dir)
	}
	slices.Sort(dirs)
	return dirs
}

func TestGlobsRunAgainReadOnlyChangedDirectories(t *testing.T) {
	testCases := []struct {
		name   string
		change func(t *testing.T, root string)
		// reads are the directories that changed in a way that the
		// globs see.
		reads []string
	}{
		{
			name:   "no change",
			change: func(*testing.T, string) {},
			reads:  []string{},
		},
		{
			name:   "added file that no glob matches",
			change: func(t *testing.T, root string) { createFile(t, root, "a/b/n.txt") },
			reads:  []string{"a/b"},
		},
		{
			name:   "added file that one glob matches and another excludes",
			change: func(t *testing.T, root string) { createFile(t, root, "a/b/n.java") },
			reads:  []string{"a/b"},
		},
		{
			name: "removed file",
			change: func(t *testing.T, root string) {
				check(t, os.Remove(filepath.Join(root, "a/c/z.java")))
			},
			reads: []string{"a/c", "link"},
		},
		{
			name: "renamed file",
			change: func(t *testing.T, root string) {
				check(t, os.Rename(filepath.Join(root, "a/d/w.java"), filepath.Join(root, "a/d/u.java")))
			},
			reads: []string{"a/d"},
		},
		{
			name: "directory renamed into the place of another",
			change: func(t *testing.T, root string) {
				check(t, os.Rename(filepath.Join(root, "a/d"), filepath.Join(root, "a/old")))
				check(t, os.Rename(filepath.Join(root, "e"), filepath.Join(root, "a/d")))
			},
			reads: []string{".", "a", "a/d", "a/old"},
		},
		{
			name: "directory replaced by a file",
			change: func(t *testing.T, root string) {
				check(t, os.RemoveAll(filepath.Join(root, "a/d")))
				createFile(t, root, "a/d")
			},
			reads: []string{"a"},
		},
		{
			name: "removed directory",
			change: func(t *testing.T, root string) {
				check(t, os.RemoveAll(filepath.Join(root, "a/b")))
			},
			reads: []string{"a"},
		},
		{
			name: "symbolic link to another directory",
			change: func(t *testing.T, root string) {
				check(t, os.Remove(filepath.Join(root, "link")))
				check(t, os.Symlink("a/d", filepath.Join(root, "link")))
			},
			reads: []string{".", "link"},
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			root, cachedGlobs, globFile := newCachedTree(t)
			testCase.change(t, root)

			globsChanged := false
			wants := make([]GlobResult, len(treeGlobs))
			for i, treeGlob := range treeGlobs {
				want, err := NewOsFs(root).Glob(treeGlob.pattern, treeGlob.excludes, FollowSymlinks)
				check(t, err)
				wants[i] = want
				globsChanged = globsChanged || !slices.Equal(want.Matches, cachedGlobs[i].Matches)
			}

			counter := newReadCounter(NewOsFs(root), nil)
			listings := NewDirListings(counter)
			restored, _, err := RestoreGlobsFromCache(listings, bytes.NewReader(globFile), globsTime.UnixMicro())
			check(t, err)
			for i, treeGlob := range treeGlobs {
				var got GlobResult
				if j := slices.IndexFunc(restored, func(g GlobResult) bool { return g.Pattern == treeGlob.pattern }); j >= 0 {
					got = restored[j]
				} else {
					got, err = listings.Glob(treeGlob.pattern, treeGlob.excludes, FollowSymlinks)
					check(t, err)
				}
				if !reflect.DeepEqual(got, wants[i]) {
					t.Errorf("%s: got %#v, want %#v", treeGlob.pattern, got, wants[i])
				}
			}
			if got := readDirs(counter); !slices.Equal(got, testCase.reads) {
				t.Errorf("globs read %q, want %q", got, testCase.reads)
			}

			counter = newReadCounter(NewOsFs(root), nil)
			changed, _ := CheckForChangedGlobs(counter, bytes.NewReader(globFile), globsTime.UnixMicro())
			if changed != globsChanged {
				t.Errorf("CheckForChangedGlobs returned %v, want %v", changed, globsChanged)
			}
			// The check stops at the first changed glob, so it may leave
			// some of the directories unread.
			if got := readDirs(counter); !changed && !slices.Equal(got, testCase.reads) ||
				changed && slices.ContainsFunc(got, func(dir string) bool { return !slices.Contains(testCase.reads, dir) }) {
				t.Errorf("CheckForChangedGlobs read %q, want %q", got, testCase.reads)
			}
		})
	}
}

func TestWriteGlobFileKeepsTheCurrentCachedListings(t *testing.T) {
	root, _, globFile := newCachedTree(t)
	listings := NewDirListings(NewOsFs(root))
	restored, _, err := RestoreGlobsFromCache(listings, bytes.NewReader(globFile), globsTime.UnixMicro())
	check(t, err)
	rewritten := &bytes.Buffer{}
	check(t, WriteGlobFile(rewritten, restored, listings))

	if want, got := decodeGlobFileListings(t, globFile), decodeGlobFileListings(t, rewritten.Bytes()); !reflect.DeepEqual(got, want) {
		t.Errorf("rewritten listings %#v, want %#v", got, want)
	}
}

func decodeGlobFileListings(t *testing.T, globFile []byte) map[string][]byte {
	t.Helper()
	decoder, err := newGlobFileDecoder(bufio.NewReader(bytes.NewReader(globFile)))
	check(t, err)
	_, err = decoder.decodeGlobs()
	check(t, err)
	records, err := decoder.decodeListingRecords(func(string) bool { return true })
	check(t, err)
	return records
}

func TestMockGlobsRunAgainReadOnlyChangedDirectories(t *testing.T) {
	files := map[string][]byte{"a/x.go": nil, "b/y.go": nil}
	listings := NewDirListings(MockFs(files))
	cached, err := listings.Glob("*/*.go", nil, FollowSymlinks)
	check(t, err)
	globFile := &bytes.Buffer{}
	check(t, WriteGlobFile(globFile, []GlobResult{cached}, listings))

	files["b/z.go"] = nil
	counter := newReadCounter(MockFs(files), nil)
	listings = NewDirListings(counter)
	_, _, err = RestoreGlobsFromCache(listings, globFile, 0)
	check(t, err)
	got, err := listings.Glob("*/*.go", nil, FollowSymlinks)
	check(t, err)
	if want := []string{"a/x.go", "b/y.go", "b/z.go"}; !slices.Equal(got.Matches, want) {
		t.Errorf("got matches %q, want %q", got.Matches, want)
	}
	if got, want := readDirs(counter), []string{"b"}; !slices.Equal(got, want) {
		t.Errorf("glob read %q, want %q", got, want)
	}
}
