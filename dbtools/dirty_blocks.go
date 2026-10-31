// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package dbtools

// dirtyBlocks marks the blocks of a file changed since the last Sync. blockSize is the I/O block
// size preferred by the file system for the file. Writing a whole block spares the file system
// reading the rest of the block before it writes. Changes are therefore tracked and written in
// whole blocks, and changes in neighboring blocks share one write call.
type dirtyBlocks struct {
	blockSize int64
	marked    []bool
}

func newDirtyBlocks(blockSize, size int64) dirtyBlocks {
	return dirtyBlocks{blockSize: blockSize, marked: make([]bool, ceilDiv(size, blockSize))}
}

func (d *dirtyBlocks) resize(size int64) {
	blocks := ceilDiv(size, d.blockSize)
	if blocks <= int64(len(d.marked)) {
		d.marked = d.marked[:blocks]
		return
	}
	d.marked = append(d.marked, make([]bool, blocks-int64(len(d.marked)))...)
}

func (d *dirtyBlocks) mark(start, end int64) {
	if start == end {
		return
	}
	for block := start / d.blockSize; block*d.blockSize < end; block++ {
		d.marked[block] = true
	}
}

// spans returns the runs of neighboring dirty blocks, cut at the end of a file of size bytes.
func (d *dirtyBlocks) spans(size int64) []span {
	var spans []span
	for block := 0; block < len(d.marked); block++ {
		if !d.marked[block] {
			continue
		}
		first := block
		for block < len(d.marked) && d.marked[block] {
			block++
		}
		spans = append(spans, span{
			start: int64(first) * d.blockSize,
			end:   min(int64(block)*d.blockSize, size),
		})
	}
	return spans
}

func (d *dirtyBlocks) clear() {
	clear(d.marked)
}
