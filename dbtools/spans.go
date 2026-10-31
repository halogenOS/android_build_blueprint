// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package dbtools

import (
	"runtime"

	"github.com/google/blueprint/parallel"
)

// span is the byte range [start, end) in a file.
type span struct {
	start, end int64
}

func (s span) size() int64 {
	return s.end - s.start
}

// forEachPart splits spans into one share per usable CPU and calls do for every part on all
// cores. It returns the error from the first failed part in order.
func forEachPart(spans []span, blockSize int64, do func(part span) error) error {
	parts := splitIntoParts(spans, runtime.GOMAXPROCS(0), blockSize)
	return parallel.Run(len(parts), func(i int) error {
		return do(parts[i])
	})
}

// splitIntoParts splits spans into parts of about equal size, one share per worker. Every worker
// then has about the same number of bytes to read or write. Every part of a span starts a whole
// number of blocks after the start of the span.
func splitIntoParts(spans []span, workers int, blockSize int64) []span {
	var total int64
	for _, s := range spans {
		total += s.size()
	}
	partSize := ceilDiv(ceilDiv(total, int64(workers)), blockSize) * blockSize
	var parts []span
	for _, s := range spans {
		for start := s.start; start < s.end; start += partSize {
			parts = append(parts, span{start: start, end: min(start+partSize, s.end)})
		}
	}
	return parts
}

func ceilDiv(a, b int64) int64 {
	return (a + b - 1) / b
}
