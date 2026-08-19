package config

// A minimal intrusive doubly-linked list for LRU recency ([01 §3.12.3] bounds).
//
// container/list would serve, but its element holds an `any` value that would
// have to be type-asserted on every eviction. Carrying the key directly keeps
// eviction total and allocation-free at the point it matters, and the list is
// small enough that owning it is cheaper than working around the generic one.
//
// It is NOT independently synchronized: every method is called with the
// resolver's mutex held. Stating that here rather than adding a second lock
// keeps the locking discipline in one place.

// listElem is one node, carrying the cache key it represents.
type listElem struct {
	key        cacheKey
	prev, next *listElem
}

// lruList is a doubly-linked list with the most recently used at the front.
type lruList struct {
	head, tail *listElem
	n          int
}

func newLRUList() *lruList { return &lruList{} }

// pushFront inserts a new node at the front and returns it.
func (l *lruList) pushFront(key cacheKey) *listElem {
	e := &listElem{key: key}
	e.next = l.head
	if l.head != nil {
		l.head.prev = e
	}
	l.head = e
	if l.tail == nil {
		l.tail = e
	}
	l.n++
	return e
}

// moveToFront marks a node most-recently-used.
func (l *lruList) moveToFront(e *listElem) {
	if e == nil || l.head == e {
		return
	}
	l.detach(e)
	e.prev, e.next = nil, l.head
	if l.head != nil {
		l.head.prev = e
	}
	l.head = e
	if l.tail == nil {
		l.tail = e
	}
	l.n++
}

// back returns the least recently used node, or nil when empty.
func (l *lruList) back() *listElem { return l.tail }

// remove unlinks a node.
func (l *lruList) remove(e *listElem) {
	if e == nil {
		return
	}
	l.detach(e)
	e.prev, e.next = nil, nil
}

// detach unlinks a node from its neighbours and decrements the count. It does
// not clear the node's own pointers; callers that reuse the node set them.
func (l *lruList) detach(e *listElem) {
	if e.prev != nil {
		e.prev.next = e.next
	} else if l.head == e {
		l.head = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else if l.tail == e {
		l.tail = e.prev
	}
	l.n--
}

// len reports the node count, used by tests to assert the list and the entry map
// stay in agreement — a divergence between them would be a memory leak that the
// entry-count bound alone would not catch.
func (l *lruList) len() int { return l.n }
