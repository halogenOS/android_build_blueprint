// Copyright 2024 Google Inc. All rights reserved.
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
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"unsafe"

	"github.com/akrylysov/pogreb"

	"github.com/google/blueprint/dbtools"
	"github.com/google/blueprint/gobtools"
	"github.com/google/blueprint/parallel"
	"github.com/google/blueprint/pool"
	"github.com/google/blueprint/proptools"
	"github.com/google/blueprint/syncmap"
)

//go:generate go run ./gobtools/codegen

const moduleActionsDbName = "module_actions.db"
const singletonActionsDbName = "singleton_actions.db"
const providersDbName = "providers.db"
const referencesDbName = "references.db"
const ninjaDbName = "ninja.db"
const recordsDbName = "records.db"
const valuesReadDbName = "values_read.db"
const orderOnlyStringsDbName = "order_only_strings.db"

var IncrementalInfoDbNames = []string{
	moduleActionsDbName,
	singletonActionsDbName,
	providersDbName,
	referencesDbName,
	ninjaDbName,
	recordsDbName,
	valuesReadDbName,
	orderOnlyStringsDbName,
}

// @auto-generate: gob
type DataCacheKey struct {
	Id string
}

func (k *DataCacheKey) bytes() []byte {
	return unsafe.Slice(unsafe.StringData(k.Id), len(k.Id))
}

type ProviderCacheKey struct {
	DataCacheKey
	ProviderId int
}

func (k *ProviderCacheKey) bytes() []byte {
	buf := make([]byte, len(k.DataCacheKey.Id), len(k.DataCacheKey.Id)+8)
	copy(buf, k.DataCacheKey.bytes())
	buf = binary.LittleEndian.AppendUint64(buf, uint64(k.ProviderId))
	return buf
}

// @auto-generate: gob
type CachedProvider struct {
	Id    *providerKey
	Value any
}

// @auto-generate: gob
type ProviderHash struct {
	Id   *providerKey
	Hash proptools.Hash
}

// @auto-generate: gob
type ModuleActionCachedData struct {
	InputHash        proptools.Hash
	ProviderHashes   []ProviderHash
	OrderOnlyStrings []string
	GlobCache        []globResultCache
	// RecordsHash is the hash of the records that the module wrote, or zero if it wrote none.
	RecordsHash      proptools.Hash
	ConfigValuesRead []ConfigValueRead
}

// @auto-generate: gob
type SingletonActionCachedData struct {
	ProviderHashes           []ProviderHash
	DependencyProviderHashes map[int]proptools.Hash
	GlobCache                []globResultCache
	ConfigValuesRead         []ConfigValueRead
}

type KeyValueStoreCache struct {
	moduleActionsDb    dbtools.KeyValueStore
	singletonActionsDb dbtools.KeyValueStore
	// Use a separate DB for providers so that we only read them when necessary.
	providerDb   dbtools.KeyValueStore
	referencesDb dbtools.KeyValueStore
	ninjaDb      dbtools.KeyValueStore
	recordsDb    dbtools.KeyValueStore
	// valuesReadDb stores, for each singleton that always runs, the hashes of the provider values
	// read by it in the last analysis.
	valuesReadDb dbtools.KeyValueStore
	// orderOnlyStringsDb stores the order-only dependencies behind each dedup phony used by a cached
	// module, under the name of the phony.
	orderOnlyStringsDb dbtools.KeyValueStore

	// storedProviderHashes contains the hash of every provider value stored or checked in this run.
	storedProviderHashes syncmap.SyncMap[proptools.Hash, struct{}]
	providerWrites       backgroundTasks
	cachedProviderHashes syncmap.SyncMap[proptools.Hash, CachedProvider]
	// decodedOrderOnlyStrings contains the order-only dependencies read in this run, keyed by the
	// name of the dedup phony.
	decodedOrderOnlyStrings syncmap.SyncMap[string, stringList]
}

var bufferPool = pool.New[bytes.Buffer]()

func (b *KeyValueStoreCache) openForTests() error {
	b.moduleActionsDb = &dbtools.InMemKeyValueStore{}
	b.singletonActionsDb = &dbtools.InMemKeyValueStore{}
	b.providerDb = &dbtools.InMemKeyValueStore{}
	b.referencesDb = &dbtools.InMemKeyValueStore{}
	b.ninjaDb = &dbtools.InMemKeyValueStore{}
	b.recordsDb = &dbtools.InMemKeyValueStore{}
	b.valuesReadDb = &dbtools.InMemKeyValueStore{}
	b.orderOnlyStringsDb = &dbtools.InMemKeyValueStore{}
	return nil
}

func (b *KeyValueStoreCache) open(dbPath string) error {
	return errors.Join(
		openDb(dbPath, moduleActionsDbName, &b.moduleActionsDb),
		openDb(dbPath, singletonActionsDbName, &b.singletonActionsDb),
		openDb(dbPath, providersDbName, &b.providerDb),
		openDb(dbPath, referencesDbName, &b.referencesDb),
		openDb(dbPath, ninjaDbName, &b.ninjaDb),
		openDb(dbPath, recordsDbName, &b.recordsDb),
		openDb(dbPath, valuesReadDbName, &b.valuesReadDb),
		openDb(dbPath, orderOnlyStringsDbName, &b.orderOnlyStringsDb),
	)
}

func openDb(dbPath string, dbName string, dbToOpen *dbtools.KeyValueStore) error {
	if *dbToOpen != nil {
		panic(fmt.Errorf("db %s is already open", dbName))
	}
	db, err := pogreb.Open(filepath.Join(dbPath, dbName),
		&pogreb.Options{FileSystem: dbtools.NewMemoryFileSystem()})
	if err != nil {
		return err
	}
	*dbToOpen = dbtools.NewCompressedStore(db)
	return nil
}

// cacheProvidersInBackground stores the providers of a module in a goroutine waited for by close.
// It waits while one store per usable CPU runs, so that only that many sets of encoded values
// are in memory.
func (b *KeyValueStoreCache) cacheProvidersInBackground(ctx gobtools.EncContext, m *moduleInfo) {
	b.providerWrites.Go(func() error {
		return m.cacheProviders(ctx, b)
	})
}

// flush waits until the providers of every module are stored, and returns why storing failed.
func (b *KeyValueStoreCache) flush() error {
	return b.providerWrites.Wait()
}

func (b *KeyValueStoreCache) close() error {
	return errors.Join(
		b.flush(),
		// Closing writes a database to disk. The order-only dependencies are written before the
		// module actions that refer to them.
		b.orderOnlyStringsDb.Close(),
		b.moduleActionsDb.Close(),
		b.singletonActionsDb.Close(),
		b.providerDb.Close(),
		b.referencesDb.Close(),
		b.ninjaDb.Close(),
		b.recordsDb.Close(),
		b.valuesReadDb.Close())
}

func (b *KeyValueStoreCache) reset(c *Context, dbPath string) error {
	c.BeginEvent("reset_build_action_cache")
	defer c.EndEvent("reset_build_action_cache")

	return errors.Join(
		c.fs.Remove(filepath.Join(dbPath, moduleActionsDbName)),
		c.fs.Remove(filepath.Join(dbPath, singletonActionsDbName)),
		c.fs.Remove(filepath.Join(dbPath, providersDbName)),
		c.fs.Remove(filepath.Join(dbPath, referencesDbName)),
		c.fs.Remove(filepath.Join(dbPath, ninjaDbName)),
		c.fs.Remove(filepath.Join(dbPath, recordsDbName)),
		c.fs.Remove(filepath.Join(dbPath, valuesReadDbName)),
		c.fs.Remove(filepath.Join(dbPath, orderOnlyStringsDbName)))
}

func (b *KeyValueStoreCache) readModuleBuildAction(ctx gobtools.EncContext, key *DataCacheKey) (*ModuleActionCachedData, error) {
	var ret ModuleActionCachedData
	if ok, err := read(ctx, b.moduleActionsDb, key.bytes(), &ret); err != nil {
		return nil, err
	} else if !ok {
		return nil, nil
	}
	return &ret, nil
}

func (b *KeyValueStoreCache) readNinjaStatements(key *DataCacheKey) ([]byte, error) {
	return b.ninjaDb.Get(key.bytes())
}

// readRecords returns the records cached under key, and false if there are none.
func (b *KeyValueStoreCache) readRecords(ctx gobtools.EncContext, key *DataCacheKey) (cachedRecordList, bool, error) {
	var ret cachedRecordList
	ok, err := read(ctx, b.recordsDb, key.bytes(), &ret)
	return ret, ok, err
}

func (b *KeyValueStoreCache) readSingletonBuildAction(ctx gobtools.EncContext, key *DataCacheKey) (*SingletonActionCachedData, error) {
	var ret SingletonActionCachedData
	if ok, err := read(ctx, b.singletonActionsDb, key.bytes(), &ret); err != nil {
		return nil, err
	} else if !ok {
		return nil, nil
	}
	return &ret, nil
}

func (b *KeyValueStoreCache) readProvider(ctx gobtools.EncContext, hash proptools.Hash, provider *providerKey) (CachedProvider, error) {
	ret, ok, err := b.loadProviderValue(ctx, hash)
	if err != nil || !ok {
		return CachedProvider{}, err
	}
	if *ret.Id != *provider {
		panic(fmt.Errorf("restored provider %#v but got provider %#v", provider, ret.Id))
	}
	return ret, nil
}

// loadProviderValue returns the provider value stored under hash, and false if none is stored.
func (b *KeyValueStoreCache) loadProviderValue(ctx gobtools.EncContext, hash proptools.Hash) (CachedProvider, bool, error) {
	if err := b.keepProviderValue(ctx, hash); err != nil {
		return CachedProvider{}, false, err
	}
	value, ok := b.cachedProviderHashes.Load(hash)
	return value, ok, nil
}

// keepProviderValue decodes the provider value stored under hash into memory, unless it is there
// already or none is stored. Each value is decoded once and then stored in memory.
func (b *KeyValueStoreCache) keepProviderValue(ctx gobtools.EncContext, hash proptools.Hash) error {
	if _, ok := b.cachedProviderHashes.Load(hash); ok {
		return nil
	}
	var value CachedProvider
	if found, err := read(ctx, b.providerDb, hash.Bytes(), &value); err != nil || !found {
		return err
	}
	// If another goroutine decoded the value at the same time, the value stored first is used, so
	// that every reader gets the same object.
	b.cachedProviderHashes.LoadOrStore(hash, value)
	return nil
}

// decodeProviderValues decodes the provider values stored under hashes on all cores and stores
// them in memory, so that readProvider returns them without reading the disk cache.
func (b *KeyValueStoreCache) decodeProviderValues(ctx gobtools.EncContext, hashes []proptools.Hash) error {
	return parallel.Run(len(hashes), func(i int) error {
		if err := b.keepProviderValue(ctx, hashes[i]); err != nil {
			return fmt.Errorf("could not decode the provider value with hash %s: %w", hashes[i].FormatUint(16), err)
		}
		return nil
	})
}

// readValuesRead returns the hashes of the provider values read by the singleton in the last
// analysis, sorted, or none if no analysis stored them.
func (b *KeyValueStoreCache) readValuesRead(ctx gobtools.EncContext, singleton string) (hashList, error) {
	var ret hashList
	found, err := read(ctx, b.valuesReadDb, valuesReadKey(singleton), &ret)
	if err != nil {
		return nil, fmt.Errorf("could not read the provider values read by singleton %s in the last analysis: %w", singleton, err)
	}
	if !found {
		return nil, nil
	}
	return ret, nil
}

func (b *KeyValueStoreCache) writeValuesRead(ctx gobtools.EncContext, singleton string, hashes hashList) error {
	return b.write(ctx, b.valuesReadDb, valuesReadKey(singleton), hashes)
}

func valuesReadKey(singleton string) []byte {
	return (&DataCacheKey{Id: singleton}).bytes()
}

// readOrderOnlyStrings returns the order-only dependencies stored for the dedup phony, and false
// if none are stored. Many modules share one phony. A list read once is stored in memory for the
// later readers.
func (b *KeyValueStoreCache) readOrderOnlyStrings(ctx gobtools.EncContext, phony string) (stringList, bool, error) {
	if deps, ok := b.decodedOrderOnlyStrings.Load(phony); ok {
		return deps, true, nil
	}
	var deps stringList
	found, err := read(ctx, b.orderOnlyStringsDb, orderOnlyStringsKey(phony), &deps)
	if err != nil {
		return nil, false, fmt.Errorf("could not read the order-only dependencies of %s: %w", phony, err)
	}
	if !found {
		return nil, false, nil
	}
	// If another goroutine decoded the list at the same time, the list stored first is used, so that
	// every reader gets the same list.
	deps, _ = b.decodedOrderOnlyStrings.LoadOrStore(phony, deps)
	return deps, true, nil
}

// writeOrderOnlyStrings stores the order-only dependencies behind the dedup phony, unless an
// earlier run stored them. The name of the phony is a hash of its dependencies. Another list is
// stored under the same name only when two lists get the same hash. The list stored first is then
// used.
func (b *KeyValueStoreCache) writeOrderOnlyStrings(ctx gobtools.EncContext, phony string, deps stringList) error {
	key := orderOnlyStringsKey(phony)
	stored, err := b.orderOnlyStringsDb.Has(key)
	if err != nil {
		return fmt.Errorf("could not look up the order-only dependencies of %s: %w", phony, err)
	}
	if stored {
		return nil
	}
	if err := b.write(ctx, b.orderOnlyStringsDb, key, deps); err != nil {
		return fmt.Errorf("could not store the order-only dependencies of %s: %w", phony, err)
	}
	return nil
}

func orderOnlyStringsKey(phony string) []byte {
	return (&DataCacheKey{Id: phony}).bytes()
}

func read(ctx gobtools.EncContext, db dbtools.KeyValueStore, key []byte, ret gobtools.CustomDec) (bool, error) {
	v, err := db.Get(key)
	if err != nil {
		return false, err
	}
	if v == nil {
		return false, nil
	}

	buf := bytes.NewReader(v)
	return true, ret.Decode(ctx, buf)
}

func (b *KeyValueStoreCache) writeModuleBuildAction(ctx gobtools.EncContext, key *DataCacheKey, data *ModuleActionCachedData) error {
	return b.write(ctx, b.moduleActionsDb, key.bytes(), data)
}

func (b *KeyValueStoreCache) writeSingletonBuildAction(ctx gobtools.EncContext, key *DataCacheKey, data *SingletonActionCachedData) error {
	return b.write(ctx, b.singletonActionsDb, key.bytes(), data)
}

// writeProvider stores a provider value under its hash, unless this or an earlier run stored it.
func (b *KeyValueStoreCache) writeProvider(ctx gobtools.EncContext, hash proptools.Hash, provider CachedProvider) error {
	if first, err := b.firstToStore(hash); err != nil || !first {
		return err
	}

	buf := bufferPool.Get()
	defer bufferPool.Put(buf)
	buf.Reset()

	if err := provider.Encode(ctx, buf); err != nil {
		return err
	}
	if err := b.providerDb.Put(hash.Bytes(), buf.Bytes()); err != nil {
		return fmt.Errorf("could not store a value of provider %s, %d bytes: %w", provider.Id.typ, buf.Len(), err)
	}
	return nil
}

// firstToStore returns whether the provider value with this hash is neither stored by an earlier
// run nor claimed by another caller of this run.
func (b *KeyValueStoreCache) firstToStore(hash proptools.Hash) (bool, error) {
	if _, claimed := b.storedProviderHashes.LoadOrStore(hash, struct{}{}); claimed {
		return false, nil
	}
	stored, err := b.providerDb.Has(hash.Bytes())
	return !stored, err
}

func (b *KeyValueStoreCache) writeNinjaStatements(key *DataCacheKey, data []byte) error {
	return b.ninjaDb.Put(key.bytes(), data)
}

func (b *KeyValueStoreCache) writeRecords(ctx gobtools.EncContext, key *DataCacheKey, records cachedRecordList) error {
	return b.write(ctx, b.recordsDb, key.bytes(), records)
}

// write encodes data to a byte buffer and stores it in db under key.
func (b *KeyValueStoreCache) write(ctx gobtools.EncContext, db dbtools.KeyValueStore, key []byte, data gobtools.CustomEnc) error {
	buf := bufferPool.Get()
	defer bufferPool.Put(buf)
	buf.Reset()

	err := data.Encode(ctx, buf)
	if err != nil {
		return err
	}
	return db.Put(key, buf.Bytes())
}
