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
	if err := WriteGlobFile(buf, cachedGlobs); err != nil {
		t.Fatal(err)
	}
	restored, _, err := RestoreGlobsFromCache(fs, buf, 0)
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

func TestRestoreGlobsFromCacheStatsEachDirectoryOnce(t *testing.T) {
	fs := &statCounter{FileSystem: cachedGlobsFs(), stats: make(map[string]int)}
	restoreCachedGlobs(t, fs)
	if want := map[string]int{"a": 1, "a/b": 1, "c": 1, "d": 1}; !reflect.DeepEqual(fs.stats, want) {
		t.Errorf("stats %v, want %v", fs.stats, want)
	}
}
