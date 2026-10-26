// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package pathtools

import (
	"iter"
	"os"
	"sync"

	"github.com/google/blueprint/syncmap"
)

// cachedListings are the listings of directories that a glob file stores, as
// records by directory. A record is decoded when a glob reads its directory.
type cachedListings struct {
	records map[string][]byte
	stats   *pathStats
}

// currentRecord returns the record of the listing of dir while dir is still
// the directory that was read and has not changed since.
func (c *cachedListings) currentRecord(dir string) ([]byte, bool) {
	record, found := c.records[dir]
	if !found {
		return nil, false
	}
	header, err := decodeListingHeader(record)
	if err != nil {
		return nil, false
	}
	info, err := c.stats.stat(dir)
	if err != nil || !info.IsDir() || info.ModTime().UnixMicro() > header.readTime {
		return nil, false
	}
	identity := identityOf(info)
	return record, identity != nil && *identity == header.identity
}

// current returns the cached listing of dir while dir is still the directory
// that was read and has not changed since.
func (c *cachedListings) current(dir string) (dirListing, bool) {
	record, current := c.currentRecord(dir)
	if !current {
		return dirListing{}, false
	}
	listing, err := decodeListing(record)
	return listing, err == nil
}

// pathStats runs one stat per path and stores the result. The globs of a glob
// file share most of their directories, and the cached listings of the
// directories are checked against the same results.
type pathStats struct {
	fs      FileSystem
	slots   readSlots
	results syncmap.SyncMap[string, statResult]
}

type statResult struct {
	info os.FileInfo
	err  error
}

func newPathStats(fs FileSystem) *pathStats {
	return &pathStats{fs: fs, slots: newReadSlots(fs)}
}

func (s *pathStats) stat(path string) (os.FileInfo, error) {
	result, found := s.results.Load(path)
	if !found {
		result, _ = s.results.LoadOrCompute(path, func() statResult {
			info, err := s.fs.Stat(path)
			return statResult{info: info, err: err}
		})
	}
	return result.info, result.err
}

// statAll stats paths at the same time, so that a later stat of one of them
// waits for nothing.
func (s *pathStats) statAll(paths iter.Seq[string]) {
	var wg sync.WaitGroup
	for path := range paths {
		s.slots.goOrRun(&wg, func() { s.stat(path) })
	}
	wg.Wait()
}
