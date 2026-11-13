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

package blueprint

import (
	"encoding/json"
	"fmt"
	"iter"
	"strings"

	"github.com/google/blueprint/gobtools"
	"github.com/google/blueprint/proptools"
	"github.com/google/blueprint/uniquelist"
)

//go:generate go run ./gobtools/codegen

// @auto-generate: gob
type ModuleBuildActionCacheInput struct {
	PropertiesHash    proptools.Hash
	DepProviderHashes []proptools.Hash
}

// ModuleUsesIncrementalWalkDeps is embedded into Modules to mark them
// as using WalkDepsProxy in methods that can be cached for incremental
// analysis.  It forces incremental analysis to compare the hashes of
// all transitive dependencies.  This causes more cache misses, so should
// be avoided in favor of propagating information into the providers of
// the direct dependencies.
type ModuleUsesIncrementalWalkDeps struct{}

func (ModuleUsesIncrementalWalkDeps) moduleUsesIncrementalWalkDeps() {}

var _ moduleUsesIncrementalWalkDeps = ModuleUsesIncrementalWalkDeps{}

type moduleUsesIncrementalWalkDeps interface {
	moduleUsesIncrementalWalkDeps()
}

// restoreModuleBuildActions restores a module from the cache if its inputs
// have not changed.  It returns true if the module was restored.
func (m *moduleInfo) restoreModuleBuildActions(ctx *Context, config any) bool {
	if !ctx.GetIncrementalEnabled() {
		// Don't restore, incremental analysis is not enabled.
		return false
	}

	// Compute the hashes of the input data.
	hash, err := proptools.CalculateHashReflection(m.properties)
	if err != nil {
		panic(newPanicErrorf(err, "failed to calculate properties hash"))
	}

	// If the module is marked as using WalkDeps then collect hashes of transitive
	// dependencies into the input hash.  Otherwise, only collect the hashes of the
	// direct dependencies, which will reduce the cache miss rate.
	_, hashTransitiveDeps := m.logicModule.(moduleUsesIncrementalWalkDeps)

	cacheInput := new(ModuleBuildActionCacheInput)
	cacheInput.PropertiesHash = hash
	cacheInput.DepProviderHashes = make([]proptools.Hash, 0, len(m.directDeps))
	for _, dep := range m.directDeps {
		if hashTransitiveDeps {
			cacheInput.DepProviderHashes = append(cacheInput.DepProviderHashes, dep.module.transitiveProvidersHash)
		} else {
			cacheInput.DepProviderHashes = append(cacheInput.DepProviderHashes, dep.module.providersHash)
		}
	}
	hash, err = proptools.CalculateHash(cacheInput)
	if err != nil {
		panic(newPanicErrorf(err, "failed to calculate cache input hash"))
	}

	// Store the cache key and hash for use when writing this module to the cache.
	m.buildActionCacheKey = &DataCacheKey{
		Id: m.moduleCacheKey(),
	}
	m.buildActionInputHash = hash

	if ctx.incrementalDebugFile != "" {
		m.incrementalDebugInfo = m.incrementalDebugData(cacheInput)
	}

	if !ctx.GetIncrementalAnalysis() {
		// Don't restore, incremental analysis is globally disabled (for example
		// because no cache is present, TARGET_PRODUCT was changed, or soong_build
		// was rebuilt).
		return false
	}

	// Read the module metadata from the cache.
	data, err := ctx.keyValueStoreCache.readModuleBuildAction(ctx.EncContext, m.buildActionCacheKey)
	if err != nil {
		panic(err)
	}
	if data == nil || m.buildActionInputHash != data.InputHash {
		// Don't restore, no cache entry or the input hash doesn't match.
		return false
	}
	if !configValuesUnchanged(config, data.ConfigValuesRead) {
		// Don't restore, a configuration value read by the module has changed.
		return false
	}
	for _, glob := range data.GlobCache {
		result, err := ctx.glob(glob.Pattern, glob.Excludes)
		if err != nil {
			panic(newPanicErrorf(err, "failed to glob for cached module: %s %s %v", m.Name(), glob.Pattern, glob.Excludes))
		}
		hash, err := proptools.CalculateHash(stringList(result))
		if err != nil {
			panic(newPanicErrorf(err, "failed to calculate hash for cached glob result: %s", m.Name()))
		}
		if hash != glob.Result {
			// Don't restore, a glob result has changed.
			return false
		}
	}

	var records cachedRecordList
	if data.RecordsHash != proptools.ZeroHash {
		var found bool
		records, found, err = ctx.keyValueStoreCache.readRecords(ctx.EncContext, m.buildActionCacheKey)
		if err != nil {
			panic(err)
		}
		if !found {
			// Don't restore, the cached records are lost.
			return false
		}
		hash, err := proptools.CalculateHash(records)
		if err != nil {
			panic(newPanicErrorf(err, "failed to calculate hash for cached records: %s", m.Name()))
		}
		if hash != data.RecordsHash {
			// Don't restore, the cached records are not the ones that the cached build actions
			// wrote, for example because a later analysis failed after it cached its records.
			return false
		}
	}

	var dedupOrderOnlyStrings []stringList
	for _, str := range data.OrderOnlyStrings {
		if !strings.HasPrefix(str, "dedup-") {
			continue
		}
		deps, found, err := ctx.keyValueStoreCache.readOrderOnlyStrings(ctx.EncContext, str)
		if err != nil {
			panic(newPanicErrorf(err, "failed to read the cached order-only dependencies of module %s", m.Name()))
		}
		if !found {
			// Don't restore, the cached order-only dependencies are lost.
			return false
		}
		dedupOrderOnlyStrings = append(dedupOrderOnlyStrings, deps)
	}

	// Restore the module from the cache.
	if m.providerInitialValueHashes == nil {
		m.providerInitialValueHashes = make([]proptools.Hash, len(providerRegistry))
	}

	m.hasUnrestoredProvider = make([]bool, len(providerRegistry))
	m.incrementalRestored = true
	// Only freed modules are cached, so the restored module is freed as well, and later code reads
	// it through ModuleProxy, as after an analysis that ran its GenerateBuildActions.
	m.freeAfterGenerateBuildActions = true

	for _, provider := range data.ProviderHashes {
		m.providerInitialValueHashes[provider.Id.id] = provider.Hash
		m.hasUnrestoredProvider[provider.Id.id] = true
	}

	m.orderOnlyStrings = data.OrderOnlyStrings
	for _, orderOnlyStrings := range dedupOrderOnlyStrings {
		ctx.updateOrderOnlyStringsInfo(uniquelist.Make(orderOnlyStrings),
			orderOnlyStringsInfo{dedup: true, incremental: true},
			func(info *orderOnlyStringsInfo) { info.dedup, info.incremental = true, true })
	}

	// The provider test runs GenerateBuildActions of the restored module, which writes the records.
	if !ctx.incrementalProviderTest {
		ctx.writeCachedRecords(records)
	}

	return true
}

// @auto-generate: gob
type hashList []proptools.Hash

// @auto-generate: gob
type stringList []string

// calculateProviderHash stores the hash of the providers of this module into
// moduleInfo.providersHash, and the hash of the providers of this module and
// all transitive dependencies into moduleInfo.transitiveProvidersHash.
func (m *moduleInfo) calculateProviderHash() {
	var err error
	m.providersHash, err = proptools.CalculateHash(hashList(m.providerInitialValueHashes))
	if err != nil {
		panic(newPanicErrorf(err, "failed to calculate providers hash"))
	}

	transitiveHashes := make([]proptools.Hash, 0, len(m.directDeps)+1)
	transitiveHashes = append(transitiveHashes, m.providersHash)
	for _, dep := range m.directDeps {
		transitiveHashes = append(transitiveHashes, dep.module.transitiveProvidersHash)
	}
	m.transitiveProvidersHash, err = proptools.CalculateHash(hashList(transitiveHashes))
	if err != nil {
		panic(newPanicErrorf(err, "failed to calculate transitive providers hash"))
	}
}

// cachedProviderIds yields the ids of the providers set by the module in GenerateBuildActions,
// which are the ones stored by the cache.
func (m *moduleInfo) cachedProviderIds() iter.Seq[int] {
	return func(yield func(int) bool) {
		for i, p := range m.providers {
			if p != nil && providerRegistry[i].mutator == "" && !yield(i) {
				return
			}
		}
	}
}

func (m *moduleInfo) cacheProviders(ctx gobtools.EncContext, buildActionsCache *KeyValueStoreCache) error {
	for i := range m.cachedProviderIds() {
		err := buildActionsCache.writeProvider(ctx, m.providerInitialValueHashes[i],
			CachedProvider{
				Id:    providerRegistry[i],
				Value: m.providers[i],
			})
		if err != nil {
			return err
		}
	}
	return nil
}

func (m *moduleInfo) cacheModuleBuildActions(ctx gobtools.EncContext, buildActionsCache *KeyValueStoreCache) {
	var providerHashes []ProviderHash
	for i := range m.cachedProviderIds() {
		providerHashes = append(providerHashes,
			ProviderHash{
				Id:   providerRegistry[i],
				Hash: m.providerInitialValueHashes[i],
			})
	}

	buildActionData := ModuleActionCachedData{
		InputHash:        m.buildActionInputHash,
		ProviderHashes:   providerHashes,
		OrderOnlyStrings: m.orderOnlyStrings,
		GlobCache:        m.globCache,
		RecordsHash:      m.recordsHash,
		ConfigValuesRead: m.configValuesRead,
	}

	err := buildActionsCache.writeModuleBuildAction(ctx, m.buildActionCacheKey, &buildActionData)
	if err != nil {
		panic(err)
	}
}

// cacheRecords stores the records that the module wrote, for writing them again when incremental
// analysis restores the module.
func (m *moduleInfo) cacheRecords(ctx *Context, records cachedRecordList) {
	hash, err := proptools.CalculateHash(records)
	if err != nil {
		panic(newPanicErrorf(err, "failed to calculate records hash"))
	}
	if err := ctx.keyValueStoreCache.writeRecords(ctx.EncContext, m.buildActionCacheKey, records); err != nil {
		panic(err)
	}
	m.recordsHash = hash
}

type depProviders struct {
	Name      string   `json:"dep_name"`
	Type      string   `json:"dep_type"`
	Variant   string   `json:"dep_variant"`
	Providers []string `json:"dep_provider_hash"`
}

func (m *moduleInfo) incrementalDebugData(inputHash *ModuleBuildActionCacheInput) []byte {
	info := struct {
		Name      string         `json:"name"`
		CacheKey  string         `json:"cache_key"`
		Type      string         `json:"type"`
		Variant   string         `json:"variant"`
		PropHash  proptools.Hash `json:"properties_hash"`
		Providers []depProviders `json:"providers"`
	}{
		Name:     m.logicModule.Name(),
		CacheKey: m.moduleCacheKey(),
		Type:     m.typeName,
		Variant:  m.variant.name,
		PropHash: inputHash.PropertiesHash,
		Providers: func() []depProviders {
			result := make([]depProviders, 0, len(m.directDeps))
			for _, d := range m.directDeps {
				dep := d.module
				dp := depProviders{
					Name:    dep.Name(),
					Type:    dep.typeName,
					Variant: dep.variant.name,
				}
				for _, p := range providerRegistry {
					if dep.providerInitialValueHashes[p.id] == proptools.ZeroHash {
						continue
					}
					dp.Providers = append(dp.Providers,
						fmt.Sprintf("%s:%x", p.typ, dep.providerInitialValueHashes[p.id]))
				}
				result = append(result, dp)
			}
			return result
		}(),
	}
	buf, _ := json.Marshal(info)
	return buf
}
