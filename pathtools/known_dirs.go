// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package pathtools

import (
	"os"
	"path/filepath"
	"time"
)

// DirStat is a stat for a directory, taken earlier.
type DirStat struct {
	// ModTime is the modification time of the directory, or a later time such
	// as its status change time. A later time only makes a glob check read the
	// directory again.
	ModTime       time.Time
	Device, Inode uint64
}

// KnownDirs returns the stat for a directory taken earlier, when it has one.
// The stat follows symbolic links, as FileSystem.Stat does.
type KnownDirs interface {
	DirStat(path string) (DirStat, bool)
}

// WithKnownDirs returns a file system whose Stat returns the stat from dirs
// for each directory that dirs has a stat for, and calls fs for every other
// path. The FileInfo for a known directory has its type, time and identity,
// and its Size is 0 and its Mode is os.ModeDir.
func WithKnownDirs(fs FileSystem, dirs KnownDirs) FileSystem {
	return &knownDirsFs{FileSystem: fs, dirs: dirs}
}

type knownDirsFs struct {
	FileSystem
	dirs KnownDirs
}

var _ FileSystem = (*knownDirsFs)(nil)

func (k *knownDirsFs) Stat(name string) (os.FileInfo, error) {
	if stat, known := k.dirs.DirStat(name); known {
		return &knownDirInfo{name: filepath.Base(name), stat: stat}, nil
	}
	return k.FileSystem.Stat(name)
}

type knownDirInfo struct {
	name string
	stat DirStat
}

var _ os.FileInfo = (*knownDirInfo)(nil)

func (i *knownDirInfo) Name() string       { return i.name }
func (i *knownDirInfo) Size() int64        { return 0 }
func (i *knownDirInfo) Mode() os.FileMode  { return os.ModeDir }
func (i *knownDirInfo) ModTime() time.Time { return i.stat.ModTime }
func (i *knownDirInfo) IsDir() bool        { return true }

// Sys returns the identity of the directory, which identityOf reads.
func (i *knownDirInfo) Sys() interface{} {
	return &dirIdentity{device: i.stat.Device, inode: i.stat.Inode}
}
