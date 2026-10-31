// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package dbtools

import (
	"errors"
	"fmt"
	"syscall"
)

// resizeAnonymous returns b resized to size bytes, in memory mapped from no file. Such memory lies
// outside the Go heap, so the cache files do not count against the soft memory limit of the Go
// runtime, which they would otherwise push the heap past. The bytes gained are zeros. When size
// does not fit into the mapping of b, the bytes move to a new mapping of at least twice the size,
// so that a file growing by many small writes is copied a few times only. b is nil or a slice
// returned by resizeAnonymous, and it is no longer valid once a new mapping was returned. Release
// the memory with unmapAnonymous.
func resizeAnonymous(b []byte, size int64) ([]byte, error) {
	if size <= int64(cap(b)) {
		gainedFrom := min(int64(len(b)), size)
		b = b[:size]
		clear(b[gainedFrom:])
		return b, nil
	}
	length := max(size, 2*int64(cap(b)))
	mapping, err := syscall.Mmap(-1, 0, int(length), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANONYMOUS)
	if err != nil {
		return nil, fmt.Errorf("could not map %d bytes of memory: %w", length, err)
	}
	copy(mapping, b)
	if err := unmapAnonymous(b); err != nil {
		return nil, errors.Join(err, unmapAnonymous(mapping))
	}
	return mapping[:size], nil
}

// unmapAnonymous releases the mapping behind b, a slice returned by resizeAnonymous.
func unmapAnonymous(b []byte) error {
	if cap(b) == 0 {
		return nil
	}
	if err := syscall.Munmap(b[:cap(b)]); err != nil {
		return fmt.Errorf("could not unmap %d bytes of memory: %w", cap(b), err)
	}
	return nil
}
