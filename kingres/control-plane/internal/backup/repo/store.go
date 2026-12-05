// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package repo is the repository layer of the backup feature (design: backup-restore-phase22.md, sections 3.1 and 8): the object store the backups and the WAL
// archive live in, the layout and the identity of a repository, the catalogue objects, and the probe that proves a repository before it is accepted.
//
// A Store is a flat space of objects named by slash-separated keys. Two kinds are planned (section 8): a directory and an S3-compatible bucket. This tree has the
// directory (DirStore); a store of the other kind has to keep the same promises: an object is published whole or not at all, a read never sees a half object, a
// key that is written with IfAbsent is written once, and the digest of what was stored is known (SHA256 of ObjectInfo).
package repo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// Errors of a store. They are values to compare with errors.Is; a store wraps them with the key.
var (
	// ErrNotExist means the store answered that the object is not there. For a fetch of WAL it is the only error that may be read as "the end of the archive"
	// (design 9.2, P14): every other error, a timeout and a refused key included, is a failure.
	ErrNotExist = errors.New("object does not exist")
	// ErrExist is returned by Put with IfAbsent when the key is taken.
	ErrExist = errors.New("object already exists")
	// ErrConflict means an object of that name exists with different content (design R4: a name never changes its content).
	ErrConflict = errors.New("an object of that name exists with different content")
	// ErrBadKey means the key is not a valid key of a store.
	ErrBadKey = errors.New("invalid object key")
	// ErrChecksum means the bytes read or written do not have the digest that was expected.
	ErrChecksum = errors.New("checksum mismatch")
	// ErrTimeout means the store did not answer within the deadline (a hung mount, design 8.7).
	ErrTimeout = errors.New("the repository did not answer in time")
)

// ObjectInfo describes a stored object.
type ObjectInfo struct {
	Key      string
	Size     int64
	Modified time.Time
	// SHA256 is the hex digest of the bytes as stored, when the store knows it ("" otherwise).
	SHA256 string
	// Meta is the small metadata the writer attached (the digest of the plaintext of a WAL segment, the compression).
	Meta map[string]string
}

// PutOptions are the options of Put.
type PutOptions struct {
	// IfAbsent makes Put fail with ErrExist when the key is taken.
	IfAbsent bool
	// ExpectSHA256, when set, is the hex digest the stored bytes must have; a different digest makes Put fail with ErrChecksum and store nothing.
	ExpectSHA256 string
	// Relaxed skips the flush of the object to disk: the caller writes many objects and flushes them all with SyncAll (a Syncer) before it publishes what they make up.
	Relaxed bool
	// Meta is stored with the object.
	Meta map[string]string
	// Size is the number of bytes that will be written when the caller knows it up front (0: not known). A store that has a limit of an object refuses a larger one before it reads.
	Size int64
}

// Store is the object store of a repository. Keys are validated by ValidKey.
type Store interface {
	// Kind is "directory" or "s3".
	Kind() string
	// Put stores the bytes of r under key. The object appears whole or not at all.
	Put(ctx context.Context, key string, r io.Reader, o PutOptions) (ObjectInfo, error)
	// Get opens an object; ErrNotExist when it is not there. The caller closes the reader.
	Get(ctx context.Context, key string) (io.ReadCloser, ObjectInfo, error)
	// Stat describes an object; ErrNotExist when it is not there.
	Stat(ctx context.Context, key string) (ObjectInfo, error)
	// List returns the objects whose key begins with prefix (a prefix of whole path elements, "" for all), sorted by key.
	List(ctx context.Context, prefix string) ([]ObjectInfo, error)
	// Children returns the names one level below prefix: an object is its name, a "directory" is its name with a trailing slash. Sorted.
	Children(ctx context.Context, prefix string) ([]string, error)
	// Delete removes an object; an object that is not there is not an error.
	Delete(ctx context.Context, key string) error
}

// MetaSuffix and TempPrefix are the names a directory store keeps for itself; a key may not use them.
const (
	MetaSuffix = ".kmeta"
	TempPrefix = ".kt-"
)

// ValidKey checks a key: slash-separated elements, none empty, none "." or "..", no NUL, no backslash, no control character, at most 1024 bytes, and no element
// that a store keeps for itself. Prefixes (for List and Children) are checked with ValidPrefix.
func ValidKey(key string) error {
	if key == "" || len(key) > 1024 {
		return fmt.Errorf("%w: %q", ErrBadKey, shorten(key))
	}
	return validElements(key)
}

// ValidPrefix is ValidKey for a prefix, which may be empty and may end with a slash.
func ValidPrefix(prefix string) error {
	if prefix == "" {
		return nil
	}
	return validElements(strings.TrimSuffix(prefix, "/"))
}

func validElements(s string) error {
	if len(s) > 1024 {
		return fmt.Errorf("%w: too long", ErrBadKey)
	}
	for _, el := range strings.Split(s, "/") {
		switch {
		case el == "" || el == "." || el == "..":
			return fmt.Errorf("%w: %q", ErrBadKey, shorten(s))
		case strings.HasSuffix(el, MetaSuffix) || strings.HasPrefix(el, TempPrefix):
			return fmt.Errorf("%w: %q uses a name that the store keeps for itself", ErrBadKey, shorten(s))
		}
		for _, r := range el {
			if r < 0x20 || r == 0x7f || r == '\\' {
				return fmt.Errorf("%w: %q", ErrBadKey, shorten(s))
			}
		}
	}
	return nil
}

func shorten(s string) string {
	if len(s) > 80 {
		return s[:80] + "..."
	}
	return s
}

// Bounded wraps a store so that the calls that touch the repository without streaming a body (Stat, List, Children, Delete, and the open of Get) return ErrTimeout
// after d: a hung mount must never hold a thread of the control plane (design 8.7). The call that did not answer is left running in its own goroutine, which is
// what a call that cannot be interrupted needs; the caller is free. d <= 0 returns the store itself.
func Bounded(s Store, d time.Duration) Store {
	if d <= 0 {
		return s
	}
	return &bounded{Store: s, d: d}
}

type bounded struct {
	Store
	d time.Duration
}

func within[T any](b *bounded, ctx context.Context, f func(context.Context) (T, error)) (T, error) {
	type res struct {
		v   T
		err error
	}
	c, cancel := context.WithTimeout(ctx, b.d)
	defer cancel()
	ch := make(chan res, 1)
	go func() {
		v, err := f(c)
		ch <- res{v, err}
	}()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-c.Done():
		var zero T
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		return zero, ErrTimeout
	}
}

func (b *bounded) Stat(ctx context.Context, key string) (ObjectInfo, error) {
	return within(b, ctx, func(c context.Context) (ObjectInfo, error) { return b.Store.Stat(c, key) })
}

func (b *bounded) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	return within(b, ctx, func(c context.Context) ([]ObjectInfo, error) { return b.Store.List(c, prefix) })
}

func (b *bounded) Children(ctx context.Context, prefix string) ([]string, error) {
	return within(b, ctx, func(c context.Context) ([]string, error) { return b.Store.Children(c, prefix) })
}

func (b *bounded) Delete(ctx context.Context, key string) error {
	_, err := within(b, ctx, func(c context.Context) (struct{}, error) { return struct{}{}, b.Store.Delete(c, key) })
	return err
}

type opened struct {
	rc   io.ReadCloser
	info ObjectInfo
}

func (b *bounded) Get(ctx context.Context, key string) (io.ReadCloser, ObjectInfo, error) {
	o, err := within(b, ctx, func(c context.Context) (opened, error) {
		rc, info, err := b.Store.Get(c, key)
		return opened{rc, info}, err
	})
	return o.rc, o.info, err
}

// DeletePrefix removes every object under prefix and returns how many it removed.
func DeletePrefix(ctx context.Context, s Store, prefix string) (int, error) {
	objs, err := s.List(ctx, prefix)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, o := range objs {
		if err := s.Delete(ctx, o.Key); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// Syncer is implemented by a store that can flush every object written with PutOptions.Relaxed at once.
type Syncer interface {
	SyncAll(ctx context.Context) error
}

// SyncAll implements Syncer for a bounded store: the flush of the store underneath, when it has one.
func (b *bounded) SyncAll(ctx context.Context) error {
	s, ok := b.Store.(Syncer)
	if !ok {
		return nil
	}
	_, err := within(b, ctx, func(c context.Context) (struct{}, error) { return struct{}{}, s.SyncAll(c) })
	return err
}
