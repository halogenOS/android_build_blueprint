// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package pathtools

import (
	"errors"
	"io/fs"
	"reflect"
	"sync"
	"testing"
)

// readCounter is a file system that counts how often each directory is read,
// and fails the reading of a directory when fail returns an error for it. fail
// gets the number of directories read so far, this one included.
type readCounter struct {
	FileSystem
	fail  func(dir string, reads int) error
	mutex sync.Mutex
	reads map[string]int
	total int
}

func newReadCounter(fsys FileSystem, fail func(dir string, reads int) error) *readCounter {
	return &readCounter{FileSystem: fsys, fail: fail, reads: make(map[string]int)}
}

func (c *readCounter) readDir(name string) ([]fs.DirEntry, *dirIdentity, error) {
	c.mutex.Lock()
	c.reads[name]++
	c.total++
	reads := c.total
	c.mutex.Unlock()
	if c.fail != nil {
		if err := c.fail(name, reads); err != nil {
			return nil, nil, err
		}
	}
	return c.FileSystem.readDir(name)
}

func TestGlobReadsEachDirectoryOnce(t *testing.T) {
	tree := MockFs(map[string][]byte{"a/b/x": nil, "a/c/y": nil, "d/z": nil, ".e/w": nil})
	testCases := []struct {
		pattern string
		reads   map[string]int
	}{
		{"**/*", map[string]int{".": 1, "a": 1, "a/b": 1, "a/c": 1, "d": 1}},
		{"*/*/*", map[string]int{".": 1, "a": 1, "a/b": 1, "a/c": 1, "d": 1}},
		{"a/**/*", map[string]int{"a": 1, "a/b": 1, "a/c": 1}},
	}
	for _, testCase := range testCases {
		t.Run(testCase.pattern, func(t *testing.T) {
			counter := newReadCounter(tree, nil)
			if _, err := NewDirListings(counter).Glob(testCase.pattern, nil, FollowSymlinks); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(counter.reads, testCase.reads) {
				t.Errorf("reads %v, want %v", counter.reads, testCase.reads)
			}
		})
	}
}

func TestDirsBelowFailsWhereAWalkInOrderFails(t *testing.T) {
	tree := MockFs(map[string][]byte{"a/b/c/x": nil, "a/b/d/x": nil, "a/e/f/x": nil, "a/g/x": nil})
	failures := map[string]error{
		"a/b/d": errors.New("a/b/d failed"),
		"a/e/f": errors.New("a/e/f failed"),
		"a/g":   errors.New("a/g failed"),
	}
	// The walk reads directories at the same time, so it runs often enough
	// for a later failure to be found first.
	for range 200 {
		counter := newReadCounter(tree, func(dir string, _ int) error { return failures[dir] })
		if dirs, err := listDirsRecursive(counter, "a", FollowSymlinks); err != failures["a/b/d"] || dirs != nil {
			t.Fatalf("got %v, %v, want the failure of a/b/d", dirs, err)
		}
	}
}

func TestDirsBelowStopsAtTheDepthLimitOfALoop(t *testing.T) {
	// Each directory below a has two links back to a, so a walk that read
	// every directory down to the depth limit would never finish. Each
	// goroutine of the walk reads one path down to the depth limit before the
	// first failure stops it, and the goroutines that start in the slots of
	// ended ones read fewer directories than that again. Reading fails after
	// maxReads directories, which ends a walk that does not stop at the first
	// failure.
	tree := MockFs(map[string][]byte{"a/f": nil, "a/b -> .": nil, "a/c -> .": nil})
	maxReads := 2 * maxDirDepth * (tree.concurrentReads() + 1)
	counter := newReadCounter(tree, func(_ string, reads int) error {
		if reads > maxReads {
			return errors.New("too many reads")
		}
		return nil
	})
	if _, err := listDirsRecursive(counter, "a", FollowSymlinks); err == nil || err.Error() != "too many symlinks" {
		t.Errorf("got error %v, want too many symlinks", err)
	}
	if counter.total > maxReads {
		t.Errorf("read %d directories, want at most %d", counter.total, maxReads)
	}
}
