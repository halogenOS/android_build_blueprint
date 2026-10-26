// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package blueprint

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/google/blueprint/pathtools"
)

//go:generate go run ./gobtools/codegen

// recordStreamBufferSize is the size of the buffers between the lines of a record stream and its
// files, so a stream uses at most this much memory for each file.
const recordStreamBufferSize = 1024 * 1024

// A recordStream is a file that modules write lines into while they generate their build actions.
type recordStream struct {
	path   string
	header string

	lock     sync.Mutex
	file     io.WriteCloser
	writer   *bufio.Writer
	writeErr error
	digest   lineDigest
}

// RegisterRecordStream registers a record stream, a file at path that modules write lines into
// with ModuleContext.WriteRecord while they generate their build actions, such as one JSON object
// per line. The first line of the file is header, and the lines of the modules follow in no
// particular order. path is relative to the top of the tree or absolute. RegisterRecordStream
// must be called before PrepareBuildActions.
//
// The lines that a module wrote are cached with its build actions, and incremental analysis writes
// them into the stream again when it restores the module, so the lines of every module in every
// analysis are contained in the file.
//
// The file is replaced only when its set of lines changed, so the modification time of the file
// does not change when an analysis writes the same lines in another order. PrepareBuildActions
// returns path among its dependencies, so a deleted file makes the primary builder run again.
func (c *Context) RegisterRecordStream(path, header string) {
	path = filepath.Clean(path)
	if _, present := c.recordStreams[path]; present {
		panic(fmt.Errorf("record stream %q is already registered", path))
	}
	if strings.Contains(header, "\n") {
		panic(fmt.Errorf("header of record stream %q contains a line break", path))
	}
	c.recordStreams[path] = &recordStream{path: path, header: header}
}

// registeredRecordStream returns the record stream registered with path, or nil if there is none.
func (c *Context) registeredRecordStream(path string) *recordStream {
	return c.recordStreams[filepath.Clean(path)]
}

// recordStreamPaths returns the paths of the registered record streams in sorted order.
func (c *Context) recordStreamPaths() []string {
	return slices.Sorted(maps.Keys(c.recordStreams))
}

// openRecordStreams opens the temporary file of every registered record stream.
func (c *Context) openRecordStreams() error {
	for _, stream := range c.recordStreams {
		if err := stream.open(c.fs); err != nil {
			return errors.Join(err, c.discardRecordStreams())
		}
	}
	return nil
}

// finishRecordStreams moves the file of every record stream whose lines changed into place.
func (c *Context) finishRecordStreams() error {
	var err error
	for _, stream := range c.recordStreams {
		err = errors.Join(err, stream.finish(c.fs))
	}
	return err
}

// discardRecordStreams removes the temporary file of every record stream and leaves the files of
// the last finished analysis.
func (c *Context) discardRecordStreams() error {
	var err error
	for _, stream := range c.recordStreams {
		err = errors.Join(err, stream.discard(c.fs))
	}
	return err
}

// A cachedRecord is a line that a module wrote into the record stream with the path Stream.
// @auto-generate: gob
type cachedRecord struct {
	Stream string
	Line   string
}

// @auto-generate: gob
type cachedRecordList []cachedRecord

// writeCachedRecords writes the records that a module restored from the cache wrote when its build
// actions were generated.
func (c *Context) writeCachedRecords(records cachedRecordList) {
	for _, record := range records {
		stream := c.registeredRecordStream(record.Stream)
		if stream == nil {
			panic(fmt.Errorf("record stream %q of a cached record is not registered", record.Stream))
		}
		stream.write(record.Line)
	}
}

func (s *recordStream) tempPath() string {
	return s.path + ".tmp"
}

func (s *recordStream) open(fs pathtools.FileSystem) error {
	if err := fs.MkdirAll(filepath.Dir(s.path), 0777); err != nil {
		return fmt.Errorf("could not create the directory of record stream %s: %w", s.path, err)
	}
	file, err := fs.OpenFile(s.tempPath(), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, OutFilePermissions)
	if err != nil {
		return fmt.Errorf("could not open record stream %s: %w", s.path, err)
	}
	s.file = file
	s.writer = bufio.NewWriterSize(file, recordStreamBufferSize)
	s.writeErr = nil
	s.digest = lineDigest{}
	s.write(s.header)
	return nil
}

// write appends line and a line break to the stream. It may be called from several goroutines at
// the same time. The first write error is stored and returned by close.
func (s *recordStream) write(line string) {
	sum := sha256.Sum256([]byte(line))

	s.lock.Lock()
	defer s.lock.Unlock()
	if s.writer == nil {
		panic(fmt.Errorf("record stream %s is written outside of PrepareBuildActions", s.path))
	}
	if s.writeErr != nil {
		return
	}
	s.digest.add(sum)
	_, err := s.writer.WriteString(line)
	if err == nil {
		err = s.writer.WriteByte('\n')
	}
	s.writeErr = err
}

// close flushes the lines into the temporary file and closes it.
func (s *recordStream) close() error {
	s.lock.Lock()
	defer s.lock.Unlock()
	if s.file == nil {
		return nil
	}
	err := s.writeErr
	if err == nil {
		err = s.writer.Flush()
	}
	err = errors.Join(err, s.file.Close())
	s.file, s.writer = nil, nil
	if err != nil {
		return fmt.Errorf("could not write record stream %s: %w", s.path, err)
	}
	return nil
}

// finish closes the stream and moves its temporary file into place, unless the file in place has
// the same set of lines.
func (s *recordStream) finish(fs pathtools.FileSystem) error {
	if err := s.close(); err != nil {
		return errors.Join(err, fs.Remove(s.tempPath()))
	}
	unchanged, err := s.fileHasSameLines(fs)
	if err != nil {
		return errors.Join(err, fs.Remove(s.tempPath()))
	}
	if unchanged {
		return fs.Remove(s.tempPath())
	}
	if err := fs.Rename(s.tempPath(), s.path); err != nil {
		return fmt.Errorf("could not move record stream %s into place: %w", s.path, err)
	}
	return nil
}

// fileHasSameLines reads the file in place and returns whether it exists and has the set of lines
// that the stream wrote. A stream ends every line with a line break, so a file whose last line has
// none has other lines.
func (s *recordStream) fileHasSameLines(fs pathtools.FileSystem) (bool, error) {
	exists, _, err := fs.Exists(s.path)
	if err != nil {
		return false, fmt.Errorf("could not check record stream %s: %w", s.path, err)
	}
	if !exists {
		return false, nil
	}
	file, err := fs.Open(s.path)
	if err != nil {
		return false, fmt.Errorf("could not open record stream %s: %w", s.path, err)
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, recordStreamBufferSize)
	var digest lineDigest
	for {
		line, err := reader.ReadBytes('\n')
		if err == io.EOF {
			return len(line) == 0 && digest == s.digest, nil
		}
		if err != nil {
			return false, fmt.Errorf("could not read record stream %s: %w", s.path, err)
		}
		digest.add(sha256.Sum256(line[:len(line)-1]))
	}
}

// discard closes the stream and removes its temporary file.
func (s *recordStream) discard(fs pathtools.FileSystem) error {
	return errors.Join(s.close(), fs.Remove(s.tempPath()))
}

// A lineDigest is the sum of the SHA-256 hashes of lines, as four 64-bit numbers that add up with
// wraparound, so it is the same for the same lines in any order.
type lineDigest [4]uint64

func (d *lineDigest) add(sum [sha256.Size]byte) {
	for i := range d {
		d[i] += binary.LittleEndian.Uint64(sum[i*8:])
	}
}
