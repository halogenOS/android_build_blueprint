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
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
)

// WriteGlobFile writes a list of glob results to a cache file for later use by CheckForChangedGlobs,
// followed by the listings of the directories that the globs depend on.
func WriteGlobFile(w io.Writer, globs []GlobResult, listings *DirListings) (err error) {
	bw := bufio.NewWriterSize(w, 16*1024*1024)
	defer func() {
		flushErr := bw.Flush()
		if err == nil {
			err = flushErr
		}
	}()
	encoder, err := newGlobFileEncoder(bw)
	if err != nil {
		return err
	}
	err = encoder.encode(globs)
	if err != nil {
		return err
	}
	return encoder.encodeListingRecords(savedListings(globs, listings))
}

// savedListings returns the records to store in the glob cache with globs: the record of
// the current listing of each directory that the globs depend on, by directory. It reads no
// directory.
func savedListings(globs []GlobResult, listings *DirListings) map[string][]byte {
	saved := make(map[string][]byte)
	for _, glob := range globs {
		for _, dep := range glob.Deps {
			if _, found := saved[dep]; found {
				continue
			}
			if listing, read := listings.loadedListing(dep); read {
				if listing.err == nil && listing.identity != nil {
					saved[dep] = encodeListing(listing)
				}
			} else if listings.cached != nil {
				if record, current := listings.cached.currentRecord(dep); current {
					saved[dep] = record
				}
			}
		}
	}
	return saved
}

// depDates checks the dependencies of cached globs against the time of the
// last glob check.
type depDates struct {
	stats           *pathStats
	globsTimeMicros int64
}

func newDepDates(stats *pathStats, globsTimeMicros int64) *depDates {
	return &depDates{stats: stats, globsTimeMicros: globsTimeMicros}
}

// globChanged returns true if any of the Deps of the cachedGlob have a timestamp newer than
// globsTimeMicros, do not exist, or have a parent that is not a directory.
func (d *depDates) globChanged(cachedGlob GlobResult) (bool, error) {
	for _, dep := range cachedGlob.Deps {
		if changed, err := d.depChanged(dep); changed || err != nil {
			return true, err
		}
	}
	return false, nil
}

func (d *depDates) depChanged(dep string) (bool, error) {
	info, err := d.stats.stat(dep)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return true, nil
	} else if err != nil {
		return true, err
	}
	return info.ModTime().UnixMicro() > d.globsTimeMicros, nil
}

// depsOf returns the dependencies of globs, each once.
func depsOf(globs []GlobResult) map[string]struct{} {
	deps := make(map[string]struct{})
	for _, glob := range globs {
		for _, dep := range glob.Deps {
			deps[dep] = struct{}{}
		}
	}
	return deps
}

// checkGlobDeps stats the dependencies of globs at the same time, each once, and passes
// each glob to visit with whether it has a dependency newer than the last glob check.
func checkGlobDeps(globs []GlobResult, dates *depDates, visit func(glob GlobResult, hasNewDep bool)) error {
	dates.stats.statAll(maps.Keys(depsOf(globs)))
	for _, glob := range globs {
		hasNewDep, err := dates.globChanged(glob)
		if err != nil {
			return err
		}
		visit(glob, hasNewDep)
	}
	return nil
}

// rerunGlob runs a cached glob again and returns a helpful error message if the result has changed.
func rerunGlob(listings *DirListings, cachedGlob GlobResult) error {
	result, err := listings.Glob(cachedGlob.Pattern, cachedGlob.Excludes, FollowSymlinks)
	if err != nil {
		return err
	}
	if !slices.Equal(result.Matches, cachedGlob.Matches) {
		changedGlobName := result.Pattern
		if len(result.Excludes) > 2 {
			changedGlobName += fmt.Sprintf(" (excluding %d other patterns)", len(result.Excludes))
		} else if len(result.Excludes) > 0 {
			changedGlobName += " (excluding " + strings.Join(result.Excludes, " and ") + ")"
		}
		return fmt.Errorf("One culprit glob (may be more): %s", changedGlobName)
	}
	return nil
}

// CheckForChangedGlobs returns true if any of the globs stored in the cache file  have changed
// the list of files they return.  It optimizes the check to finish in a few hundred ms even when
// there are tens of thousands of globs in the cache by first checking the modification time of
// any directories that were recursed during the original glob runs, and only rerunning globs
// whose relevant directories have been modified. A glob that runs again reads only the
// directories that changed, and reads the listings of the others from the cache file.
//
// All errors are treated as finding modified globs in order to gracefully fall back to always
// rerunning analysis.  If a modified glob is found an error is also returned that contains
// a helpful message to print to the console.
func CheckForChangedGlobs(fs FileSystem, r io.Reader, globsTimeMicros int64) (bool, error) {
	globsFileDecoder, err := newGlobFileDecoder(bufio.NewReaderSize(r, 16*1024*1024))
	if err != nil {
		if errors.Is(err, errBadMagic) {
			return true, fmt.Errorf("glob cache version is out of date")
		}
		return true, fmt.Errorf("failed to create glob file decoder: %w", err)
	}
	cachedGlobs, err := globsFileDecoder.decodeGlobs()
	if err != nil {
		return true, fmt.Errorf("failed to decode glob file: %w", err)
	}

	// First, check if any of the deps are newer than the last time globs were checked.
	// Only globs with a newer dep need to run again.
	stats := newPathStats(fs)
	var globsWithNewDeps []GlobResult
	err = checkGlobDeps(cachedGlobs, newDepDates(stats, globsTimeMicros), func(glob GlobResult, hasNewDep bool) {
		if hasNewDep {
			globsWithNewDeps = append(globsWithNewDeps, glob)
		}
	})
	if err != nil {
		return true, err
	}
	if len(globsWithNewDeps) == 0 {
		return false, nil
	}

	// Then rerun those globs over the cached listings of the directories they depend on, and
	// check if we got the same results as before.
	deps := depsOf(globsWithNewDeps)
	records, err := globsFileDecoder.decodeListingRecords(func(dir string) bool {
		_, needed := deps[dir]
		return needed
	})
	if err != nil {
		return true, fmt.Errorf("failed to decode glob file: %w", err)
	}
	listings := NewDirListings(fs)
	listings.useCached(&cachedListings{records: records, stats: stats})
	if err := rerunGlobs(listings, globsWithNewDeps); err != nil {
		return true, err
	}

	return false, nil
}

// rerunGlobs runs cached globs again over listings, and returns a helpful error message if the
// result of one has changed, or the error of one that failed.
func rerunGlobs(listings *DirListings, cachedGlobs []GlobResult) error {
	cachedGlobsChan := make(chan GlobResult)

	var errFromRerun error
	var errMutex sync.Mutex

	wg := sync.WaitGroup{}

	for i := 0; i < runtime.NumCPU()*2; i++ {
		wg.Add(1)
		go func() {
			for cachedGlob := range cachedGlobsChan {
				// If we've already found a changed glob, just finish consuming the channel
				// without running any more globs.
				errMutex.Lock()
				found := errFromRerun != nil
				errMutex.Unlock()
				if found {
					continue
				}
				if err := rerunGlob(listings, cachedGlob); err != nil {
					errMutex.Lock()
					if errFromRerun == nil {
						errFromRerun = err
					}
					errMutex.Unlock()
				}
			}
			wg.Done()
		}()
	}

	for _, cachedGlob := range cachedGlobs {
		cachedGlobsChan <- cachedGlob
	}
	close(cachedGlobsChan)

	wg.Wait()

	return errFromRerun
}

type RestoredGlobsMetrics struct {
	CachedGlobs   uint64
	RestoredGlobs uint64
}

// RestoreGlobsFromCache returns a list of globs loaded from the glob cache whose dependencies are
// unchanged. It makes listings use the listings of the glob cache, so that the globs that run
// again read only the directories that changed.
func RestoreGlobsFromCache(listings *DirListings, r io.Reader, globsTimeMicros int64) ([]GlobResult, RestoredGlobsMetrics, error) {
	metrics := RestoredGlobsMetrics{}
	globsFileDecoder, err := newGlobFileDecoder(bufio.NewReaderSize(r, 16*1024*1024))
	if err != nil {
		if errors.Is(err, errBadMagic) {
			return nil, metrics, nil
		}
		return nil, metrics, fmt.Errorf("failed to create glob file decoder: %w", err)
	}
	cachedGlobs, err := globsFileDecoder.decodeGlobs()
	if err != nil {
		return nil, metrics, fmt.Errorf("failed to decode glob file: %w", err)
	}

	stats := newPathStats(listings.fsys)
	var restoredGlobs []GlobResult
	err = checkGlobDeps(cachedGlobs, newDepDates(stats, globsTimeMicros), func(glob GlobResult, hasNewDep bool) {
		if !hasNewDep {
			restoredGlobs = append(restoredGlobs, glob)
		}
	})
	if err != nil {
		return nil, metrics, err
	}
	metrics.CachedGlobs = uint64(len(cachedGlobs))
	metrics.RestoredGlobs = uint64(len(restoredGlobs))

	records, err := globsFileDecoder.decodeListingRecords(func(string) bool { return true })
	if err != nil {
		return nil, metrics, fmt.Errorf("failed to decode glob file: %w", err)
	}
	listings.useCached(&cachedListings{records: records, stats: stats})

	return restoredGlobs, metrics, nil
}
