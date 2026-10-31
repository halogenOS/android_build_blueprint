// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package dbtools

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
	"syscall"

	"github.com/akrylysov/pogreb/fs"
)

// NewMemoryFileSystem returns a pogreb file system whose writable files have their whole contents
// in memory from open to close. Opening such a file reads all of it with one reader per usable CPU.
// Read and write calls use only the memory. Sync and Close write the blocks changed since the last
// Sync with one writer per usable CPU, and then commit the file to the disk.
// Files opened only for reading are memory-mapped, as by pogreb's default file system.
func NewMemoryFileSystem() fs.FileSystem {
	return memoryFileSystem{FileSystem: fs.OSMMap}
}

type memoryFileSystem struct {
	fs.FileSystem
}

func (m memoryFileSystem) OpenFile(name string, flag int, perm os.FileMode) (fs.File, error) {
	switch {
	case flag&(os.O_WRONLY|os.O_RDWR) == 0:
		return m.FileSystem.OpenFile(name, flag, perm)
	case flag&os.O_WRONLY != 0:
		return nil, fmt.Errorf("could not open %s: files loaded into memory are read from the disk, so write-only mode is not supported", name)
	case flag&os.O_APPEND != 0:
		return nil, fmt.Errorf("could not open %s: files loaded into memory do not support append mode", name)
	}
	disk, err := os.OpenFile(name, flag, perm)
	if err != nil {
		return nil, fmt.Errorf("could not open %s: %w", name, err)
	}
	f, err := loadMemoryFile(disk)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("could not read %s into memory: %w", name, err), disk.Close())
	}
	return f, nil
}

// memoryFile is a pogreb file whose contents are in memory from open to close. Every byte of
// contents outside the dirty blocks is on the disk.
type memoryFile struct {
	disk *os.File
	// offset is the position for Read, Write and Seek, called by pogreb from one goroutine at a time.
	offset int64

	mu       sync.RWMutex
	contents []byte
	dirty    dirtyBlocks
	closed   bool
}

var _ fs.File = (*memoryFile)(nil)

func loadMemoryFile(disk *os.File) (*memoryFile, error) {
	info, err := disk.Stat()
	if err != nil {
		return nil, fmt.Errorf("could not read the file information: %w", err)
	}
	blockSize, err := ioBlockSize(info)
	if err != nil {
		return nil, err
	}
	contents, err := resizeAnonymous(nil, info.Size())
	if err != nil {
		return nil, err
	}
	err = forEachPart([]span{{start: 0, end: info.Size()}}, blockSize, func(part span) error {
		if _, err := disk.ReadAt(contents[part.start:part.end], part.start); err != nil {
			return fmt.Errorf("could not read %d bytes at offset %d: %w", part.size(), part.start, err)
		}
		return nil
	})
	if err != nil {
		return nil, errors.Join(err, unmapAnonymous(contents))
	}
	return &memoryFile{disk: disk, contents: contents, dirty: newDirtyBlocks(blockSize, info.Size())}, nil
}

func ioBlockSize(info os.FileInfo) (int64, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Blksize <= 0 {
		return 0, errors.New("the file system reports no I/O block size for the file")
	}
	return int64(stat.Blksize), nil
}

// resizeLocked resizes contents to size bytes. New bytes are zeros, and the blocks that contain
// them are dirty, because the disk file can still have bytes there from before it shrank.
func (f *memoryFile) resizeLocked(size int64) error {
	gainedFrom := min(int64(len(f.contents)), size)
	contents, err := resizeAnonymous(f.contents, size)
	if err != nil {
		return err
	}
	f.contents = contents
	f.dirty.resize(size)
	f.dirty.mark(gainedFrom, size)
	return nil
}

func (f *memoryFile) WriteAt(p []byte, off int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return 0, os.ErrClosed
	}
	end := off + int64(len(p))
	if end > int64(len(f.contents)) {
		if err := f.resizeLocked(end); err != nil {
			return 0, err
		}
	}
	copy(f.contents[off:], p)
	f.dirty.mark(off, end)
	return len(p), nil
}

func (f *memoryFile) Write(p []byte) (int, error) {
	n, err := f.WriteAt(p, f.offset)
	f.offset += int64(n)
	return n, err
}

func (f *memoryFile) Truncate(size int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return os.ErrClosed
	}
	return f.resizeLocked(size)
}

func (f *memoryFile) Slice(start int64, end int64) ([]byte, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.closed {
		return nil, os.ErrClosed
	}
	if end > int64(len(f.contents)) {
		return nil, io.EOF
	}
	return slices.Clone(f.contents[start:end]), nil
}

func (f *memoryFile) ReadAt(p []byte, off int64) (int, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.closed {
		return 0, os.ErrClosed
	}
	if off >= int64(len(f.contents)) {
		return 0, io.EOF
	}
	n := copy(p, f.contents[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (f *memoryFile) Read(p []byte) (int, error) {
	n, err := f.ReadAt(p, f.offset)
	f.offset += int64(n)
	return n, err
}

func (f *memoryFile) Seek(offset int64, whence int) (int64, error) {
	var base int64
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		base = f.offset
	case io.SeekEnd:
		f.mu.RLock()
		base = int64(len(f.contents))
		f.mu.RUnlock()
	default:
		return 0, fmt.Errorf("could not seek: unknown whence %d", whence)
	}
	if base+offset < 0 {
		return 0, fmt.Errorf("could not seek to the negative offset %d", base+offset)
	}
	f.offset = base + offset
	return f.offset, nil
}

func (f *memoryFile) Stat() (os.FileInfo, error) {
	stat, err := f.disk.Stat()
	if err != nil {
		return nil, fmt.Errorf("could not read the file information: %w", err)
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	return sizedFileInfo{FileInfo: stat, size: int64(len(f.contents))}, nil
}

func (f *memoryFile) Sync() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return os.ErrClosed
	}
	return f.syncLocked()
}

// syncLocked does not clear the dirty blocks when a write or fsync fails. The next Sync writes them
// again.
func (f *memoryFile) syncLocked() error {
	err := forEachPart(f.dirty.spans(int64(len(f.contents))), f.dirty.blockSize, func(part span) error {
		if _, err := f.disk.WriteAt(f.contents[part.start:part.end], part.start); err != nil {
			return fmt.Errorf("could not write %d bytes at offset %d: %w", part.size(), part.start, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	// The disk file still has the bytes past the end of a file that shrank.
	if err := f.disk.Truncate(int64(len(f.contents))); err != nil {
		return fmt.Errorf("could not set the file size to %d bytes: %w", len(f.contents), err)
	}
	if err := f.disk.Sync(); err != nil {
		return fmt.Errorf("could not commit the file to the disk: %w", err)
	}
	f.dirty.clear()
	return nil
}

func (f *memoryFile) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return os.ErrClosed
	}
	errs := []error{f.syncLocked()}
	if err := f.disk.Close(); err != nil {
		errs = append(errs, fmt.Errorf("could not close the file: %w", err))
	}
	errs = append(errs, unmapAnonymous(f.contents))
	f.closed = true
	f.contents, f.dirty = nil, dirtyBlocks{}
	return errors.Join(errs...)
}

type sizedFileInfo struct {
	os.FileInfo
	size int64
}

func (i sizedFileInfo) Size() int64 {
	return i.size
}
