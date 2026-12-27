// Package topics holds the eviction every messagequeue provider's cache needs.
package topics

import "sync"

// Evict removes value from cache if it is still what topic maps to. A publisher
// or consumer closed twice must not take out the one built to replace it.
func Evict[T comparable](mu sync.Locker, cache map[string]T, topic string, value T) {
	mu.Lock()
	defer mu.Unlock()

	if cache[topic] == value {
		delete(cache, topic)
	}
}
