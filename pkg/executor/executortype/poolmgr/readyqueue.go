// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"context"
	"errors"
	"sync"
	"time"

	"k8s.io/client-go/util/workqueue"
)

// readyFIFO signals actual insertions, including delayed adds and keys
// requeued by Done. Client-go serializes Push and Pop under its queue lock.
// One signal covers the nonempty FIFO. Only its owner may call Get.
type readyFIFO struct {
	workqueue.Queue[string]
	ready chan struct{}
}

func (f *readyFIFO) Push(key string) {
	f.Queue.Push(key)
	if f.Len() == 1 {
		f.ready <- struct{}{}
	}
}

func (f *readyFIFO) Pop() string {
	key := f.Queue.Pop()
	if f.Len() > 0 {
		f.ready <- struct{}{}
	}
	return key
}

// Keep the blocking client-go Get private. A goroutine per wait would
// outlive canceled requests and steal keys from subsequent callers.
type readyPodQueue struct {
	queue   workqueue.TypedDelayingInterface[string]
	ready   chan struct{}
	stopped chan struct{}
	once    sync.Once
}

func newReadyPodQueue(name string) *readyPodQueue {
	ready := make(chan struct{}, 1)
	fifo := &readyFIFO{Queue: workqueue.DefaultQueue[string](), ready: ready}
	base := workqueue.NewTypedWithConfig(workqueue.TypedQueueConfig[string]{Name: name, Queue: fifo})
	queue := workqueue.NewTypedDelayingQueueWithConfig(workqueue.TypedDelayingQueueConfig[string]{Name: name, Queue: base})
	return &readyPodQueue{queue: queue, ready: ready, stopped: make(chan struct{})}
}

func (q *readyPodQueue) AddAfter(key string, delay time.Duration) {
	q.queue.AddAfter(key, delay)
}

func (q *readyPodQueue) Done(key string) {
	q.queue.Done(key)
}

func (q *readyPodQueue) ShutDown() {
	q.once.Do(func() {
		close(q.stopped)
		q.queue.ShutDown()
	})
}

var errReadyQueueStopped = errors.New("readypod controller is not running")

func (q *readyPodQueue) get(ctx context.Context) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-q.stopped:
		return "", errReadyQueueStopped
	case <-q.ready:
	}
	// Cancellation may have won concurrently with delivery of the signal.
	// Leave the key in the FIFO and transfer the signal to another waiter.
	if err := ctx.Err(); err != nil {
		q.ready <- struct{}{}
		return "", err
	}
	if q.queue.ShuttingDown() {
		return "", errReadyQueueStopped
	}
	key, quit := q.queue.Get()
	if quit {
		return "", errReadyQueueStopped
	}
	return key, nil
}
