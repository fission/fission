// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fscache

import (
	"container/list"
	"sync"
)

type Queue struct {
	items *list.List
	mutex sync.Mutex
}

func NewQueue() *Queue {
	return &Queue{
		items: list.New(),
	}
}

func (q *Queue) Push(item *svcWait) {
	q.mutex.Lock()
	defer q.mutex.Unlock()
	item.position = q.items.PushBack(item)
}

// remove reports whether the waiter was still in this queue. list.Remove
// leaves the list unchanged for elements already popped or in another group.
func (q *Queue) remove(position *list.Element) bool {
	q.mutex.Lock()
	defer q.mutex.Unlock()
	before := q.items.Len()
	q.items.Remove(position)
	return q.items.Len() < before
}

func (q *Queue) Pop() *svcWait {
	q.mutex.Lock()
	defer q.mutex.Unlock()

	item := q.items.Front()
	if item == nil {
		return nil
	}
	q.items.Remove(item)
	svcWait, ok := item.Value.(*svcWait)
	if !ok {
		return nil
	}
	return svcWait
}

func (q *Queue) Expired() int {
	q.mutex.Lock()
	defer q.mutex.Unlock()

	expired := 0
	svcExpired := []*list.Element{}
	for item := q.items.Front(); item != nil; item = item.Next() {
		svcWait, ok := item.Value.(*svcWait)
		if !ok {
			continue
		}
		if svcWait.ctx.Err() != nil {
			close(svcWait.svcChannel)
			svcExpired = append(svcExpired, item)
			expired = expired + 1
		}
	}

	for _, item := range svcExpired {
		q.items.Remove(item)
	}

	return expired
}

func (q *Queue) Len() int {
	q.mutex.Lock()
	defer q.mutex.Unlock()
	return q.items.Len()
}
