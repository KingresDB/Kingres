// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"
)

// MemStore is a store in memory with hooks for faults. It keeps the promises of a Store (an object is whole or not there; IfAbsent writes once) and is the fake
// that the tests of the archive, the engine and the orchestration use; it is also the model that a second implementation of Store is held to.
type MemStore struct {
	mu   sync.Mutex
	objs map[string]memObj
	// Fail is called before every operation ("put", "get", "stat", "list", "children", "delete") and the operation is not done when it returns an error.
	Fail func(op, key string) error
	// AfterPut is called after an object was stored; an error is returned to the caller although the object is there (a lost answer).
	AfterPut func(key string) error
	// Now stands for the clock of the store.
	Now func() time.Time
}

type memObj struct {
	data []byte
	info ObjectInfo
}

// NewMemStore returns an empty store.
func NewMemStore() *MemStore { return &MemStore{objs: map[string]memObj{}} }

// Kind implements Store.
func (m *MemStore) Kind() string { return "memory" }

func (m *MemStore) fail(op, key string) error {
	if m.Fail != nil {
		return m.Fail(op, key)
	}
	return nil
}

func (m *MemStore) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

// Put implements Store.
func (m *MemStore) Put(ctx context.Context, key string, r io.Reader, o PutOptions) (ObjectInfo, error) {
	if err := ValidKey(key); err != nil {
		return ObjectInfo{}, err
	}
	if err := m.fail("put", key); err != nil {
		return ObjectInfo{}, err
	}
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, ctxReader{ctx, r}); err != nil {
		return ObjectInfo{}, err
	}
	sum := sha256.Sum256(buf.Bytes())
	hexsum := hex.EncodeToString(sum[:])
	if o.ExpectSHA256 != "" && !strings.EqualFold(o.ExpectSHA256, hexsum) {
		return ObjectInfo{}, fmt.Errorf("%w: %s", ErrChecksum, key)
	}
	m.mu.Lock()
	if _, ok := m.objs[key]; ok && o.IfAbsent {
		m.mu.Unlock()
		return ObjectInfo{}, fmt.Errorf("%w: %s", ErrExist, key)
	}
	meta := map[string]string{}
	for k, v := range o.Meta {
		meta[k] = v
	}
	info := ObjectInfo{Key: key, Size: int64(buf.Len()), Modified: m.now(), SHA256: hexsum, Meta: meta}
	m.objs[key] = memObj{data: buf.Bytes(), info: info}
	m.mu.Unlock()
	if m.AfterPut != nil {
		if err := m.AfterPut(key); err != nil {
			return ObjectInfo{}, err
		}
	}
	return info, nil
}

// Get implements Store.
func (m *MemStore) Get(ctx context.Context, key string) (io.ReadCloser, ObjectInfo, error) {
	if err := ValidKey(key); err != nil {
		return nil, ObjectInfo{}, err
	}
	if err := m.fail("get", key); err != nil {
		return nil, ObjectInfo{}, err
	}
	m.mu.Lock()
	o, ok := m.objs[key]
	m.mu.Unlock()
	if !ok {
		return nil, ObjectInfo{}, fmt.Errorf("%w: %s", ErrNotExist, key)
	}
	return io.NopCloser(bytes.NewReader(o.data)), o.info, nil
}

// Stat implements Store.
func (m *MemStore) Stat(ctx context.Context, key string) (ObjectInfo, error) {
	if err := ValidKey(key); err != nil {
		return ObjectInfo{}, err
	}
	if err := m.fail("stat", key); err != nil {
		return ObjectInfo{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objs[key]
	if !ok {
		return ObjectInfo{}, fmt.Errorf("%w: %s", ErrNotExist, key)
	}
	return o.info, nil
}

// List implements Store.
func (m *MemStore) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	if err := ValidPrefix(prefix); err != nil {
		return nil, err
	}
	if err := m.fail("list", prefix); err != nil {
		return nil, err
	}
	p := prefix
	if p != "" && !strings.HasSuffix(p, "/") {
		p += "/"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []ObjectInfo
	for k, o := range m.objs {
		if strings.HasPrefix(k, p) || k == strings.TrimSuffix(prefix, "/") {
			oi := o.info
			oi.SHA256, oi.Meta = "", nil
			out = append(out, oi)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// Children implements Store.
func (m *MemStore) Children(ctx context.Context, prefix string) ([]string, error) {
	if err := ValidPrefix(prefix); err != nil {
		return nil, err
	}
	if err := m.fail("children", prefix); err != nil {
		return nil, err
	}
	p := prefix
	if p != "" && !strings.HasSuffix(p, "/") {
		p += "/"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := map[string]bool{}
	for k := range m.objs {
		if !strings.HasPrefix(k, p) {
			continue
		}
		rest := k[len(p):]
		if i := strings.Index(rest, "/"); i >= 0 {
			seen[rest[:i+1]] = true
		} else {
			seen[rest] = true
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}

// Delete implements Store.
func (m *MemStore) Delete(ctx context.Context, key string) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	if err := m.fail("delete", key); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.objs, key)
	m.mu.Unlock()
	return nil
}

// Corrupt changes one byte of a stored object without touching its recorded digest (a test of a damaged repository).
func (m *MemStore) Corrupt(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objs[key]
	if !ok || len(o.data) == 0 {
		return false
	}
	o.data = append([]byte(nil), o.data...)
	o.data[len(o.data)/2] ^= 0xff
	m.objs[key] = o
	return true
}
