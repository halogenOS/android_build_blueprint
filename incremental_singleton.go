// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package blueprint

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/google/blueprint/proptools"
	"github.com/google/blueprint/syncmap"
)

// decodeValuesReadBySingletons starts decoding, on all cores, the provider values read in the
// last analysis by the singletons that always run, so that they read them from memory when they
// run. The returned tasks must be waited for before the singletons run.
func (c *Context) decodeValuesReadBySingletons() *backgroundTasks {
	decoding := &backgroundTasks{}
	if !c.GetIncrementalEnabled() || !c.GetIncrementalAnalysis() {
		return decoding
	}
	decoding.Go(func() error {
		hashes, err := c.readValuesReadBySingletons()
		if err != nil {
			return err
		}
		return c.keyValueStoreCache.decodeProviderValues(c.EncContext, hashes)
	})
	return decoding
}

// readValuesReadBySingletons returns the hashes of the provider values read in the last analysis
// by the singletons that always run, each once.
func (c *Context) readValuesReadBySingletons() ([]proptools.Hash, error) {
	seen := make(map[proptools.Hash]struct{})
	var hashes []proptools.Hash
	for _, info := range c.singletonInfo {
		if info.incrementalSupported {
			continue
		}
		read, err := c.keyValueStoreCache.readValuesRead(c.EncContext, info.name)
		if err != nil {
			return nil, err
		}
		for _, hash := range read {
			if _, ok := seen[hash]; !ok {
				seen[hash] = struct{}{}
				hashes = append(hashes, hash)
			}
		}
	}
	return hashes, nil
}

// storeValuesRead stores the hashes of the provider values read by the singleton, for the next
// analysis to decode ahead of it, unless they are the ones stored by the last analysis.
func (c *Context) storeValuesRead(info *singletonInfo, valuesRead *valuesReadLog) error {
	read := valuesRead.sorted()
	last, err := c.keyValueStoreCache.readValuesRead(c.EncContext, info.name)
	if err != nil || slices.Equal(read, last) {
		return err
	}
	if err := c.keyValueStoreCache.writeValuesRead(c.EncContext, info.name, read); err != nil {
		return fmt.Errorf("could not store the provider values read by singleton %s: %w", info.name, err)
	}
	return nil
}

// valuesReadLog records the hashes of the cached provider values read by a singleton that always
// runs, which may read them from several goroutines.
type valuesReadLog struct {
	hashes syncmap.SyncMap[proptools.Hash, struct{}]
}

// record records the hash of the value of provider set by `owner`, if the cache stores it. A nil
// log records nothing.
func (l *valuesReadLog) record(owner *commonIncrementalInfo, provider *providerKey) {
	if l == nil {
		return
	}
	if hash, cached := owner.cachedValueHash(provider); cached {
		addToSet(&l.hashes, hash)
	}
}

// sorted returns the recorded hashes, sorted.
func (l *valuesReadLog) sorted() hashList {
	var hashes hashList
	l.hashes.Range(func(hash proptools.Hash, _ struct{}) bool {
		hashes = append(hashes, hash)
		return true
	})
	slices.SortFunc(hashes, compareHashes)
	return hashes
}

func compareHashes(a, b proptools.Hash) int {
	return cmp.Compare(a[0], b[0])
}
