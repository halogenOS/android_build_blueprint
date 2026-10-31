// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package dbtools

import (
	"bytes"
	"compress/flate"
	"fmt"
	"io"

	"github.com/google/blueprint/pool"
)

// CompressedStore stores each value of the wrapped store compressed with flate. Values are
// compressed and decompressed in the goroutine that calls Put or Get.
type CompressedStore struct {
	store KeyValueStore
}

var _ KeyValueStore = (*CompressedStore)(nil)

func NewCompressedStore(store KeyValueStore) *CompressedStore {
	return &CompressedStore{store: store}
}

func (s *CompressedStore) Put(key []byte, value []byte) error {
	compressed := buffers.Get()
	defer buffers.Put(compressed)
	compressed.Reset()

	if err := deflate(compressed, value); err != nil {
		return fmt.Errorf("could not compress a value of %d bytes: %w", len(value), err)
	}
	if err := s.store.Put(key, compressed.Bytes()); err != nil {
		return fmt.Errorf("could not store a compressed value of %d bytes: %w", compressed.Len(), err)
	}
	return nil
}

func (s *CompressedStore) Get(key []byte) ([]byte, error) {
	compressed, err := s.store.Get(key)
	if err != nil {
		return nil, fmt.Errorf("could not read a compressed value: %w", err)
	}
	if compressed == nil {
		return nil, nil
	}
	value, err := inflate(compressed)
	if err != nil {
		return nil, fmt.Errorf("could not decompress a stored value of %d bytes: %w", len(compressed), err)
	}
	return value, nil
}

func (s *CompressedStore) Has(key []byte) (bool, error) {
	has, err := s.store.Has(key)
	if err != nil {
		return false, fmt.Errorf("could not look up a key of a compressed value: %w", err)
	}
	return has, nil
}

func (s *CompressedStore) Close() error {
	if err := s.store.Close(); err != nil {
		return fmt.Errorf("could not close the store of compressed values: %w", err)
	}
	return nil
}

var buffers = pool.New[bytes.Buffer]()

// BestSpeed compresses each value quickly, so compression adds little time to the analysis that
// produces it.
var deflaters = pool.NewWith(func() *flate.Writer {
	w, err := flate.NewWriter(nil, flate.BestSpeed)
	if err != nil {
		panic(fmt.Errorf("could not create a flate writer: %w", err))
	}
	return w
})

// inflater is a reader returned by flate.NewReader, together with its flate.Resetter.
type inflater struct {
	io.Reader
	flate.Resetter
}

var inflaters = pool.NewWith(func() *inflater {
	r := flate.NewReader(bytes.NewReader(nil))
	// The documentation of flate.NewReader promises that its reader implements flate.Resetter.
	return &inflater{Reader: r, Resetter: r.(flate.Resetter)}
})

func deflate(dst *bytes.Buffer, value []byte) error {
	w := deflaters.Get()
	defer deflaters.Put(w)
	w.Reset(dst)

	if _, err := w.Write(value); err != nil {
		return err
	}
	return w.Close()
}

func inflate(compressed []byte) ([]byte, error) {
	r := inflaters.Get()
	defer inflaters.Put(r)
	if err := r.Reset(bytes.NewReader(compressed), nil); err != nil {
		return nil, err
	}

	// Get returns nil only for a missing key, so an empty value starts as a non-nil empty slice.
	value := bytes.NewBuffer([]byte{})
	if _, err := value.ReadFrom(r); err != nil {
		return nil, err
	}
	return value.Bytes(), nil
}
