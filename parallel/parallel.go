// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package parallel

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
)

// Run runs task for every index in [0, n) on one goroutine per usable CPU and returns once all of
// them are done. Once a task fails, the indices above the lowest failed index are skipped. Run
// returns the error of the lowest failed index, or raises its panic again on the goroutine of the
// caller, so the result does not depend on how the goroutines ran.
func Run(n int, task func(i int) error) error {
	return run(min(runtime.GOMAXPROCS(0), n), n, task)
}

// RunLimited is Run with at most limit tasks running at once, for tasks that each use a share of a
// resource that only limit of them can use together.
func RunLimited(limit, n int, task func(i int) error) error {
	return run(min(runtime.GOMAXPROCS(0), limit, n), n, task)
}

func run(goroutines, n int, task func(i int) error) error {
	var next atomic.Int64
	var failure lowestFailure
	failure.index.Store(int64(n))
	var workers sync.WaitGroup
	for range goroutines {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := next.Add(1) - 1; i < failure.index.Load(); i = next.Add(1) - 1 {
				if err := runTask(task, int(i)); err != nil {
					failure.record(i, err)
				}
			}
		}()
	}
	workers.Wait()
	if p, ok := failure.err.(*taskPanic); ok {
		panic(p)
	}
	return failure.err
}

// runTask returns the error of task for i, or its panic together with the stack of the task.
func runTask(task func(i int) error, i int) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = &taskPanic{value: r, stack: debug.Stack()}
		}
	}()
	return task(i)
}

// lowestFailure stores the error of the lowest index whose task failed.
type lowestFailure struct {
	// index is the lowest failed index, or the number of indices while none failed.
	index atomic.Int64
	mu    sync.Mutex
	err   error
}

func (f *lowestFailure) record(i int64, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i < f.index.Load() {
		f.index.Store(i)
		f.err = err
	}
}

// taskPanic is a panic recovered on a task of Run, with the stack of the task.
type taskPanic struct {
	value any
	stack []byte
}

func (p *taskPanic) Error() string {
	return fmt.Sprintf("%v\n%s", p.value, p.stack)
}
