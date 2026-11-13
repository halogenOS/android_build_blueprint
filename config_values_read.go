// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package blueprint

import (
	"fmt"

	"github.com/google/blueprint/proptools"
)

//go:generate go run ./gobtools/codegen

// ConfigValueRead is one configuration value that a module or singleton read: the key under which
// the configuration knows the value, and the hash of the value it had.
// @auto-generate: gob
type ConfigValueRead struct {
	Key  string
	Hash proptools.Hash
}

// ConfigValueReader is a module or singleton that reports the configuration values it read. The
// cache restores it only while the configuration hashes each of them as it was read.
type ConfigValueReader interface {
	// ConfigValuesRead returns the configuration values read so far, sorted by key, or an error
	// where it could not hash one of them.
	ConfigValuesRead() ([]ConfigValueRead, error)
}

// ConfigValueHasher is a configuration that hashes the current value of a key reported through
// ConfigValueReader.
type ConfigValueHasher interface {
	ConfigValueHash(key string) (proptools.Hash, error)
}

// configValuesReadBy returns the configuration values that moduleOrSingleton, named name, read, or
// none where it does not report them.
func configValuesReadBy(name string, moduleOrSingleton any) []ConfigValueRead {
	reader, ok := moduleOrSingleton.(ConfigValueReader)
	if !ok {
		return nil
	}
	reads, err := reader.ConfigValuesRead()
	if err != nil {
		panic(newPanicErrorf(err, "failed to read the configuration values read by %s", name))
	}
	return reads
}

// configValuesUnchanged returns whether config still hashes every value of reads as it was read.
func configValuesUnchanged(config any, reads []ConfigValueRead) bool {
	for _, read := range reads {
		hash, err := config.(ConfigValueHasher).ConfigValueHash(read.Key)
		if err != nil {
			panic(fmt.Errorf("could not hash the current value of configuration key %q: %w", read.Key, err))
		}
		if hash != read.Hash {
			return false
		}
	}
	return true
}
