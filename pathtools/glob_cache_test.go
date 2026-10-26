// Copyright 2025 Google Inc. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package pathtools

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"reflect"
	"slices"
	"sync"
	"testing"
)

func TestEncodeDecodeGlobCache(t *testing.T) {
	globs := []GlobResult{
		{
			Pattern: "*/*.go",
			Deps:    []string{"a", "b"},
			Matches: []string{"a/a.go", "b/b.go"},
		},
		{
			Pattern:  "*/*.c",
			Excludes: []string{"*/a.c", "*/b.c"},
			Deps:     []string{"c", "d"},
			Matches:  []string{"c/c.c", "d/d.c"},
		},
	}
	listings := map[string]dirListing{
		"a": {
			entries:  []dirEntry{{name: "a.go"}, {name: "b", mode: fs.ModeDir}, {name: "c", mode: fs.ModeSymlink}},
			identity: &dirIdentity{device: 2049, inode: 1 << 40},
			readTime: 1700000000000000,
		},
		"a/b": {entries: []dirEntry{}, identity: &dirIdentity{device: 2049, inode: 7}, readTime: 1},
	}
	records := make(map[string][]byte)
	for dir, listing := range listings {
		records[dir] = encodeListing(listing)
	}

	buf := &bytes.Buffer{}
	w := bufio.NewWriter(buf)
	encoder, err := newGlobFileEncoder(w)
	if err != nil {
		t.Fatalf("failed to create encoder: %s", err)
	}
	err = encoder.encode(globs)
	if err != nil {
		t.Fatalf("failed to encode globs: %s", err)
	}
	err = encoder.encodeListingRecords(records)
	if err != nil {
		t.Fatalf("failed to encode listings: %s", err)
	}
	err = w.Flush()
	if err != nil {
		t.Fatalf("failed to flush writer: %s", err)
	}

	r := bufio.NewReader(buf)
	decoder, err := newGlobFileDecoder(r)
	if err != nil {
		t.Fatalf("failed to create decoder: %s", err)
	}
	i, errPromise := decoder.iter()
	decodedGlobs := slices.Collect(i)
	if err := errPromise(); err != nil {
		t.Fatalf("failed to decode globs: %s", err)
	}

	if !reflect.DeepEqual(globs, decodedGlobs) {
		t.Errorf("expected globs %#v, got %#v", globs, decodedGlobs)
	}
	decodedRecords, err := decoder.decodeListingRecords(func(dir string) bool { return dir != "a/b" })
	if err != nil {
		t.Fatalf("failed to decode listings: %s", err)
	}
	if len(decodedRecords) != 1 {
		t.Errorf("expected only the record of a, got %q", slices.Collect(maps.Keys(decodedRecords)))
	}
	decodedListing, err := decodeListing(decodedRecords["a"])
	if err != nil {
		t.Fatalf("failed to decode the listing of a: %s", err)
	}
	if !reflect.DeepEqual(listings["a"], decodedListing) {
		t.Errorf("expected listing %#v, got %#v", listings["a"], decodedListing)
	}
}

// cachedGlobs are globs written by an earlier run over the files of
// cachedGlobsFs: the directory of the last one is gone.
var cachedGlobs = []GlobResult{
	{Pattern: "a/*.go", Deps: []string{"a"}, Matches: []string{"a/a.go"}},
	{Pattern: "a/*/*.go", Deps: []string{"a", "a/b"}, Matches: []string{"a/b/b.go"}},
	{Pattern: "*/*.go", Deps: []string{"a", "a/b", "c"}, Matches: []string{"a/a.go", "c/c.go"}},
	{Pattern: "d/*.go", Deps: []string{"d"}},
}

func cachedGlobsFs() FileSystem {
	return MockFs(map[string][]byte{"a/a.go": nil, "a/b/b.go": nil, "c/c.go": nil})
}

func restoreCachedGlobs(t *testing.T, fs FileSystem) []string {
	t.Helper()
	buf := &bytes.Buffer{}
	if err := WriteGlobFile(buf, cachedGlobs, NewDirListings(fs)); err != nil {
		t.Fatal(err)
	}
	restored, _, err := RestoreGlobsFromCache(NewDirListings(fs), buf, 0)
	if err != nil {
		t.Fatal(err)
	}
	patterns := make([]string, 0, len(restored))
	for _, glob := range restored {
		patterns = append(patterns, glob.Pattern)
	}
	slices.Sort(patterns)
	return patterns
}

func TestRestoreGlobsFromCacheRestoresEveryUnchangedGlob(t *testing.T) {
	if got, want := restoreCachedGlobs(t, cachedGlobsFs()), []string{"*/*.go", "a/*.go", "a/*/*.go"}; !slices.Equal(got, want) {
		t.Errorf("restored %q, want %q", got, want)
	}
}

// statCounter is a file system that counts the stats of each path.
type statCounter struct {
	FileSystem
	mutex sync.Mutex
	stats map[string]int
}

func (c *statCounter) Stat(name string) (os.FileInfo, error) {
	c.mutex.Lock()
	c.stats[name]++
	c.mutex.Unlock()
	return c.FileSystem.Stat(name)
}

// failingWriter is a writer whose every write fails.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("write failed")
}

func TestWriteGlobFileReportsAFailedWrite(t *testing.T) {
	if err := WriteGlobFile(failingWriter{}, cachedGlobs, NewDirListings(cachedGlobsFs())); err == nil {
		t.Error("WriteGlobFile succeeded on a writer whose every write fails")
	}
}

func TestTruncatedGlobFileReportsTheDecodeError(t *testing.T) {
	// A glob file cut off in its last glob.
	buf := &bytes.Buffer{}
	w := bufio.NewWriter(buf)
	encoder, err := newGlobFileEncoder(w)
	if err != nil {
		t.Fatal(err)
	}
	if err := encoder.encode(cachedGlobs); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	buf.Truncate(buf.Len() - 1)
	truncated := buf.Bytes()

	if _, err := CheckForChangedGlobs(cachedGlobsFs(), bytes.NewReader(truncated), 0); !errors.Is(err, io.EOF) {
		t.Errorf("CheckForChangedGlobs returned %v, want an error wrapping %v", err, io.EOF)
	}
	if _, _, err := RestoreGlobsFromCache(NewDirListings(cachedGlobsFs()), bytes.NewReader(truncated), 0); !errors.Is(err, io.EOF) {
		t.Errorf("RestoreGlobsFromCache returned %v, want an error wrapping %v", err, io.EOF)
	}
}

func TestCorruptGlobFileReportsAnError(t *testing.T) {
	header := []byte(globFileMagic)
	length := func(n int64) []byte { return binary.AppendVarint(nil, n) }
	oneGlob := slices.Concat(header, length(1))
	noGlobs := slices.Concat(header, length(0))
	testCases := []struct {
		name     string
		globFile []byte
		want     error
	}{
		{"negative glob count", slices.Concat(header, length(-1)), errCorruptGlobFile},
		{"negative string length", slices.Concat(oneGlob, length(-1)), errCorruptGlobFile},
		{"huge string length", slices.Concat(oneGlob, length(1<<62)), io.EOF},
		{"negative list length", slices.Concat(oneGlob, length(0), length(-1)), errCorruptGlobFile},
		{"huge list length", slices.Concat(oneGlob, length(0), length(1<<62)), io.EOF},
		{"negative listing count", slices.Concat(noGlobs, length(-1)), errCorruptGlobFile},
		{"negative record length", slices.Concat(noGlobs, length(1), length(1), []byte("a"), length(-1)), errCorruptGlobFile},
		{"huge record length", slices.Concat(noGlobs, length(1), length(1), []byte("a"), length(1<<62)), io.EOF},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			_, _, err := RestoreGlobsFromCache(NewDirListings(cachedGlobsFs()), bytes.NewReader(testCase.globFile), 0)
			if !errors.Is(err, testCase.want) {
				t.Errorf("RestoreGlobsFromCache returned %v, want an error wrapping %v", err, testCase.want)
			}
		})
	}
}

func TestCorruptListingRecordIsNotUsed(t *testing.T) {
	header := encodeListing(dirListing{identity: &dirIdentity{device: 1, inode: 2}, readTime: 3})
	header = header[:len(header)-1] // without the entry count
	length := func(n int64) []byte { return binary.AppendVarint(nil, n) }
	testCases := []struct {
		name   string
		record []byte
	}{
		{"cut off header", header[:1]},
		{"negative entry count", slices.Concat(header, length(-1))},
		{"huge entry count", slices.Concat(header, length(1<<62))},
		{"huge name length", slices.Concat(header, length(1), length(1<<62))},
		{"mode beyond 32 bits", slices.Concat(header, length(1), length(1), []byte("a"), binary.AppendUvarint(nil, 1<<32))},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			if listing, err := decodeListing(testCase.record); !errors.Is(err, errCorruptGlobFile) {
				t.Errorf("decodeListing returned %#v, %v, want an error wrapping %v", listing, err, errCorruptGlobFile)
			}
		})
	}
}

func TestRestoreGlobsFromCacheStatsEachDirectoryOnce(t *testing.T) {
	fs := &statCounter{FileSystem: cachedGlobsFs(), stats: make(map[string]int)}
	restoreCachedGlobs(t, fs)
	if want := map[string]int{"a": 1, "a/b": 1, "c": 1, "d": 1}; !reflect.DeepEqual(fs.stats, want) {
		t.Errorf("stats %v, want %v", fs.stats, want)
	}
}
