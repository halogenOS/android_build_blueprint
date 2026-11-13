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
	// ConfigValuesRead returns the configuration values read so far, sorted by key.
	ConfigValuesRead() []ConfigValueRead
}

// ConfigValueHasher is a configuration that hashes the current value of a key reported through
// ConfigValueReader.
type ConfigValueHasher interface {
	ConfigValueHash(key string) (proptools.Hash, error)
}

// configValuesReadBy returns the configuration values that reader read, or none where it does not
// report them.
func configValuesReadBy(reader any) []ConfigValueRead {
	if reader, ok := reader.(ConfigValueReader); ok {
		return reader.ConfigValuesRead()
	}
	return nil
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
