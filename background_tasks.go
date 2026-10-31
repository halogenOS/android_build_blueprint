// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package blueprint

import (
	"fmt"
	"runtime"
	"sync"
)

// backgroundTasks runs functions in goroutines, at most one per usable CPU at a time, and stores
// the first of their errors for the code that waits for them. Once a task has failed, tasks
// started later do not run.
type backgroundTasks struct {
	running sync.WaitGroup
	// slots has one slot per usable CPU, and each running task occupies one.
	slots     chan struct{}
	makeSlots sync.Once

	mu            sync.Mutex
	err           error
	otherFailures int
}

// Go runs task in a goroutine of its own. It waits until fewer tasks run than there are usable
// CPUs, so that the work of waiting tasks is not started yet.
func (t *backgroundTasks) Go(task func() error) {
	if t.firstError() != nil {
		return
	}
	t.makeSlots.Do(func() {
		t.slots = make(chan struct{}, runtime.GOMAXPROCS(0))
	})
	t.slots <- struct{}{}
	t.running.Add(1)
	go func() {
		defer t.running.Done()
		defer func() { <-t.slots }()
		if err := task(); err != nil {
			t.recordError(err)
		}
	}()
}

func (t *backgroundTasks) firstError() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.err
}

func (t *backgroundTasks) recordError(err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err == nil {
		t.err = err
	} else {
		t.otherFailures++
	}
}

// Wait waits until every task started so far has returned, and returns the first error of a
// task together with the number of other tasks that failed.
func (t *backgroundTasks) Wait() error {
	t.running.Wait()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.otherFailures > 0 {
		return fmt.Errorf("%w (and %d more tasks failed)", t.err, t.otherFailures)
	}
	return t.err
}
