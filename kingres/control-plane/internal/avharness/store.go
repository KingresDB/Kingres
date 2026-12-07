// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avharness

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
)

// Statement shapes of reads (ReadSpec.Shape) and writes (WriteSpec.Shape). A store may support fewer; the workload
// asks the store which ones it knows.
const (
	// Read shapes: every one returns, per transaction value, the keys of the rows it saw.
	ShapeWindow  = "window"  // SELECT tx, array_agg(k) ... WHERE tx >= lo GROUP BY tx          (aggregate, may be pushed down)
	ShapeScan    = "scan"    // SELECT tx, k ... WHERE tx >= lo                                 (plain rows)
	ShapeOrdered = "ordered" // SELECT tx, array_agg(k) FROM (SELECT ... ORDER BY k) GROUP BY tx (a sort under the aggregate)
	ShapeKeys    = "keys"    // SELECT tx, k ... WHERE k = ANY($1) for the keys of chosen transactions (point reads, several groups)

	// Write shapes: how the rows of one transaction are sent.
	WriteMultiRow   = "multirow"   // BEGIN; one INSERT with a row per group; COMMIT
	WriteStatements = "statements" // BEGIN; one INSERT per row; COMMIT
	WriteAutocommit = "autocommit" // one multi-row INSERT without BEGIN (the statement is the distributed transaction)
	WriteUnnest     = "unnest"     // BEGIN; INSERT ... SELECT FROM unnest(arrays); COMMIT
)

// ReadSpec is one cross-group read.
type ReadSpec struct {
	Shape string
	Lo    int64   // ShapeWindow, ShapeScan, ShapeOrdered: every transaction value >= Lo
	Txs   []int64 // ShapeKeys: these transactions...
	Keys  []int64 // ... and all of their keys
}

// WriteSpec is one distributed transaction: Rows are inserted, or (a retire) deleted by key.
type WriteSpec struct {
	Tx     int64
	Rows   []Row
	Shape  string
	Retire bool
}

// Store is what the workload needs from a database. Process numbers identify clients: a store may keep one
// connection per process. All methods are safe for concurrent use by different processes.
type Store interface {
	// Write runs the transaction. It returns nil when the commit was acknowledged, an error made with Definite when the
	// transaction certainly did not commit, and any other error when it is not known.
	Write(ctx context.Context, process int, w WriteSpec) error
	// Read runs the statement and returns, per transaction value seen, the keys of the rows.
	Read(ctx context.Context, process int, r ReadSpec) ([]Seen, error)
	// FinalRead returns the whole table; it is called after the faults were healed.
	FinalRead(ctx context.Context) ([]Seen, error)
	// Entries is the number of entry points (nodes) a client can use; Via(process) is the one process uses.
	Entries() int
	// ReadShapes and WriteShapes list what the store supports.
	ReadShapes() []string
	WriteShapes() []string
}

type definiteError struct{ err error }

func (e definiteError) Error() string { return e.err.Error() }
func (e definiteError) Unwrap() error { return e.err }

// Definite marks an error of Write as "the transaction certainly did not commit".
func Definite(err error) error {
	if err == nil {
		return nil
	}
	return definiteError{err}
}

// IsDefinite says whether err was made by Definite.
func IsDefinite(err error) bool {
	var d definiteError
	return errors.As(err, &d)
}

// Layout knows which keys live in which group, so that a transaction can be made to span groups, and hands out
// every key once.
type Layout struct {
	mu     sync.Mutex
	groups []int
	pools  map[int][]int64
	next   map[int]int
}

// NewLayout builds a layout from the group of each candidate key.
func NewLayout(keyGroup map[int64]int) *Layout {
	l := &Layout{pools: map[int][]int64{}, next: map[int]int{}}
	keys := make([]int64, 0, len(keyGroup))
	for k := range keyGroup {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	for _, k := range keys {
		g := keyGroup[k]
		if _, ok := l.pools[g]; !ok {
			l.groups = append(l.groups, g)
		}
		l.pools[g] = append(l.pools[g], k)
	}
	sort.Ints(l.groups)
	return l
}

// Groups lists the groups that have keys.
func (l *Layout) Groups() []int { return append([]int(nil), l.groups...) }

// Take returns the next unused key of the group.
func (l *Layout) Take(g int) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	i := l.next[g]
	if i >= len(l.pools[g]) {
		return 0, fmt.Errorf("avharness: the keys of group %d are used up (%d); enlarge the key pool", g, len(l.pools[g]))
	}
	l.next[g] = i + 1
	return l.pools[g][i], nil
}

// Reset makes every key available again (the table of the keys was emptied).
func (l *Layout) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.next = map[int]int{}
}

// Group returns the group of a key handed out earlier, or false.
func (l *Layout) Group(k int64) (int, bool) {
	for g, p := range l.pools {
		i := sort.Search(len(p), func(i int) bool { return p[i] >= k })
		if i < len(p) && p[i] == k {
			return g, true
		}
	}
	return 0, false
}
