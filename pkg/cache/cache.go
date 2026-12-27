// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"fmt"
	"sync"
	"time"

	ferror "github.com/fission/fission/pkg/error"
)

type (
	Value[V any] struct {
		ctime time.Time
		atime time.Time
		value V
	}
	Cache[K comparable, V any] struct {
		lock                sync.RWMutex
		cache               map[K]*Value[V]
		ctimeExpiry         time.Duration
		atimeExpiry         time.Duration
		expiryCheckInterval time.Duration
		sweepPending        bool
	}
)

func (c *Cache[K, V]) IsOld(v *Value[V]) bool {
	return c.expiredAt(v, time.Now())
}

func (c *Cache[K, V]) expiredAt(v *Value[V], now time.Time) bool {
	return (c.ctimeExpiry != 0 && now.Sub(v.ctime) > c.ctimeExpiry) ||
		(c.atimeExpiry != 0 && now.Sub(v.atime) > c.atimeExpiry)
}

func MakeCache[K comparable, V any](ctimeExpiry, atimeExpiry time.Duration) *Cache[K, V] {
	interval := time.Minute
	if ctimeExpiry > 0 && ctimeExpiry < interval {
		interval = ctimeExpiry
	}
	if atimeExpiry > 0 && atimeExpiry < interval {
		interval = atimeExpiry
	}
	// Don't check too often to avoid high CPU usage
	if interval < 100*time.Millisecond {
		interval = 100 * time.Millisecond
	}

	return &Cache[K, V]{
		cache:               make(map[K]*Value[V]),
		ctimeExpiry:         ctimeExpiry,
		atimeExpiry:         atimeExpiry,
		expiryCheckInterval: interval,
	}
}

func (c *Cache[K, V]) Get(key K) (V, error) {
	c.lock.Lock()
	defer c.lock.Unlock()

	var zero V
	val, ok := c.cache[key]
	if !ok {
		return zero, ferror.MakeError(ferror.ErrorNotFound,
			fmt.Sprintf("key '%v' not found", key))
	}
	now := time.Now()
	if c.expiredAt(val, now) {
		delete(c.cache, key)
		return zero, ferror.MakeError(ferror.ErrorNotFound,
			fmt.Sprintf("key '%v' expired (atime %v)", key, val.atime))
	}
	// update atime
	val.atime = now
	return val.value, nil
}

// Set inserts a missing or expired key. A live key returns its value and an error.
func (c *Cache[K, V]) Set(key K, value V) (V, error) {
	c.lock.Lock()
	defer c.lock.Unlock()

	now := time.Now()
	if val, ok := c.cache[key]; ok && !c.expiredAt(val, now) {
		val.atime = now
		return val.value, ferror.MakeError(ferror.ErrorNameExists, "key already exists")
	}
	c.scheduleSweep()
	c.cache[key] = &Value[V]{
		value: value,
		ctime: now,
		atime: now,
	}
	var zero V
	return zero, nil
}

func (c *Cache[K, V]) Upsert(key K, value V) {
	c.lock.Lock()
	defer c.lock.Unlock()

	now := time.Now()
	c.scheduleSweep()
	c.cache[key] = &Value[V]{
		value: value,
		ctime: now,
		atime: now,
	}
}

func (c *Cache[K, V]) Delete(key K) {
	c.lock.Lock()
	defer c.lock.Unlock()

	delete(c.cache, key)
}

// CompareAndDelete removes key only if its current value still matches old.
// The function form allows Cache to continue storing non-comparable values.
func CompareAndDelete[K, V comparable](c *Cache[K, V], key K, old V) {
	c.lock.Lock()
	defer c.lock.Unlock()
	if current, ok := c.cache[key]; ok && current.value == old {
		delete(c.cache, key)
	}
}

func (c *Cache[K, V]) Copy() map[K]V {
	c.lock.RLock()
	defer c.lock.RUnlock()

	now := time.Now()
	mapCopy := make(map[K]V, len(c.cache))
	for k, v := range c.cache {
		if !c.expiredAt(v, now) {
			mapCopy[k] = v.value
		}
	}
	return mapCopy
}

// scheduleSweep runs under the write lock. Keep at most one timer pending
// and release the cache after its last entry expires.
func (c *Cache[K, V]) scheduleSweep() {
	if c.sweepPending || (c.ctimeExpiry == 0 && c.atimeExpiry == 0) {
		return
	}
	c.sweepPending = true
	time.AfterFunc(c.expiryCheckInterval, c.sweep)
}

func (c *Cache[K, V]) sweep() {
	c.lock.Lock()
	defer c.lock.Unlock()
	c.sweepPending = false
	now := time.Now()
	for k, v := range c.cache {
		if c.expiredAt(v, now) {
			delete(c.cache, k)
		}
	}
	if len(c.cache) != 0 {
		c.scheduleSweep()
	}
}
