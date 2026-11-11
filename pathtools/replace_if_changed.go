// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package pathtools

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
)

// OpenWithReplaceIfChanged opens path for writing new content, but does not write the file while
// the written bytes equal its current content. The first differing byte starts a temporary file
// next to path. The temporary file contains the equal bytes read back from path, followed by
// everything written after them. Commit renames it over path. When the content is the same, path
// is not written and its modification time does not change. Close removes a temporary file that
// Commit did not rename, so after a failed write path still has its complete old content.
// Memory use is the size of the largest Write. An open writer uses up to two files of fs at once.
func OpenWithReplaceIfChanged(fs FileSystem, path string) (*ReplaceIfChangedWriter, error) {
	w := &ReplaceIfChangedWriter{fs: fs, path: path}
	current, err := fs.Open(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := w.createReplacement(); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, fmt.Errorf("could not open %s to compare its content: %w", path, err)
	default:
		w.current = current
	}
	return w, nil
}

// MaxOpenReplaceIfChangedWriters returns how many writers from OpenWithReplaceIfChanged can be open
// on fs at once. A writer that has one file of fs open can wait for its second one, so more
// writers than half the open files of fs could wait for each other forever.
func MaxOpenReplaceIfChangedWriters(fs FileSystem) int {
	return max(1, fs.concurrentReads()/2)
}

var _ io.WriteCloser = (*ReplaceIfChangedWriter)(nil)

// ReplaceIfChangedWriter is the writer returned by OpenWithReplaceIfChanged.
type ReplaceIfChangedWriter struct {
	fs   FileSystem
	path string
	// current is the file at path, or nil when there is none.
	current ReaderAtSeekerCloser
	// matched counts the bytes written so far, all equal to the start of current.
	matched int64
	// replacement is the temporary file with the new content, set once the content differs from
	// current. It is nil until then.
	replacement WriteTruncateCloser
	// currentBytes contains the bytes of current that one Write compares with.
	currentBytes []byte
	// failure is the error of the first Write that failed. Every later Write and Commit returns it.
	failure error
}

func (w *ReplaceIfChangedWriter) Write(p []byte) (int, error) {
	if w.failure != nil {
		return 0, w.failure
	}
	written, err := w.write(p)
	w.failure = err
	return written, err
}

func (w *ReplaceIfChangedWriter) write(p []byte) (int, error) {
	if w.replacement != nil {
		written, err := w.replacement.Write(p)
		if err != nil {
			return written, fmt.Errorf("could not write the file that replaces %s: %w", w.path, err)
		}
		return written, nil
	}
	same, err := w.countMatchingBytes(p)
	if err != nil {
		return 0, err
	}
	w.matched += int64(same)
	if same == len(p) {
		return same, nil
	}
	if err := w.startReplacement(); err != nil {
		return same, err
	}
	written, err := w.write(p[same:])
	return same + written, err
}

// countMatchingBytes returns how many leading bytes of p equal the bytes of current that follow the
// matched ones.
func (w *ReplaceIfChangedWriter) countMatchingBytes(p []byte) (int, error) {
	if cap(w.currentBytes) < len(p) {
		w.currentBytes = make([]byte, len(p))
	}
	read, err := w.readCurrent(w.currentBytes[:len(p)])
	if err != nil {
		return 0, err
	}
	old := w.currentBytes[:read]
	if bytes.HasPrefix(p, old) {
		return read, nil
	}
	same := 0
	for p[same] == old[same] {
		same++
	}
	return same, nil
}

// readCurrent reads the bytes of current that follow the matched ones into buf and returns how many
// it read. Fewer than len(buf) means that current ends there.
func (w *ReplaceIfChangedWriter) readCurrent(buf []byte) (int, error) {
	read, err := w.current.ReadAt(buf, w.matched)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, fmt.Errorf("could not read %s to compare its content: %w", w.path, err)
	}
	return read, nil
}

// currentEndsAfterMatch returns whether current does not have bytes after the matched ones.
func (w *ReplaceIfChangedWriter) currentEndsAfterMatch() (bool, error) {
	read, err := w.readCurrent(make([]byte, 1))
	return read == 0, err
}

func (w *ReplaceIfChangedWriter) temporaryPath() string {
	return w.path + ".tmp"
}

func (w *ReplaceIfChangedWriter) createReplacement() error {
	replacement, err := w.fs.OpenFile(w.temporaryPath(), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, OutFilePermissions)
	if err != nil {
		return fmt.Errorf("could not create the file that replaces %s: %w", w.path, err)
	}
	w.replacement = replacement
	return nil
}

// startReplacement creates the temporary file and copies the matched bytes of current into it.
func (w *ReplaceIfChangedWriter) startReplacement() error {
	if err := w.createReplacement(); err != nil {
		return err
	}
	if _, err := io.Copy(w.replacement, io.NewSectionReader(w.current, 0, w.matched)); err != nil {
		return fmt.Errorf("could not copy the unchanged start of %s: %w", w.path, err)
	}
	return nil
}

// Commit renames the new content over path when it differs from the current content. It returns
// the error of a failed Write without changing path.
func (w *ReplaceIfChangedWriter) Commit() error {
	if w.failure != nil {
		return w.failure
	}
	if w.replacement == nil {
		unchanged, err := w.currentEndsAfterMatch()
		if err != nil || unchanged {
			return err
		}
		if err := w.startReplacement(); err != nil {
			return err
		}
	}
	replacement := w.replacement
	w.replacement = nil
	err := replacement.Close()
	if err == nil {
		err = w.fs.Rename(w.temporaryPath(), w.path)
	}
	if err != nil {
		return errors.Join(fmt.Errorf("could not replace %s: %w", w.path, err), w.fs.Remove(w.temporaryPath()))
	}
	return nil
}

// Close closes the files of w and removes the temporary file when Commit did not rename it.
func (w *ReplaceIfChangedWriter) Close() error {
	var err error
	if w.current != nil {
		err = w.current.Close()
	}
	if w.replacement != nil {
		err = errors.Join(err, w.replacement.Close(), w.fs.Remove(w.temporaryPath()))
	}
	return err
}
