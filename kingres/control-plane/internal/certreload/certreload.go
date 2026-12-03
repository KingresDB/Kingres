// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package certreload serves the TLS certificate of the REST port from files that
// can change while the server runs (design K21-C7): a renewed certificate takes
// effect without a restart, which would stop the instances. The files are looked
// at once a minute, by modification time and size; a pair that does not load (a
// half-written renewal, a key that does not match) is not used and the one that
// works stays.
package certreload

import (
	"crypto/tls"
	"fmt"
	"os"
	"sync"
	"time"
)

// DefaultInterval is how often the files are looked at.
const DefaultInterval = time.Minute

type stamp struct {
	mod  time.Time
	size int64
}

// Reloader holds the certificate of the REST port.
type Reloader struct {
	certFile, keyFile string
	interval          time.Duration
	now               func() time.Time
	// OnReload is called with the result of a change: nil error for a certificate
	// that was loaded, the error for a pair that was refused. It may be nil.
	OnReload func(err error)

	mu      sync.Mutex
	cert    *tls.Certificate
	stamps  [2]stamp
	checked time.Time
	// bad is the stamp of a pair that failed to load, so that it is not read again and
	// again until a file changes.
	bad [2]stamp
}

// New loads the pair once; it fails when it cannot (the server does not start
// with a certificate that is not valid, as before).
func New(certFile, keyFile string) (*Reloader, error) {
	r := &Reloader{certFile: certFile, keyFile: keyFile, interval: DefaultInterval, now: time.Now}
	st, err := r.stat()
	if err != nil {
		return nil, err
	}
	c, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("loading the TLS certificate: %w", err)
	}
	r.cert, r.stamps, r.checked = &c, st, r.now()
	return r, nil
}

func (r *Reloader) stat() ([2]stamp, error) {
	var out [2]stamp
	for i, f := range []string{r.certFile, r.keyFile} {
		fi, err := os.Stat(f)
		if err != nil {
			return out, err
		}
		out[i] = stamp{fi.ModTime(), fi.Size()}
	}
	return out, nil
}

// GetCertificate is tls.Config.GetCertificate.
func (r *Reloader) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.now().Sub(r.checked) >= r.interval {
		r.checked = r.now()
		r.reloadLocked()
	}
	return r.cert, nil
}

func (r *Reloader) reloadLocked() {
	st, err := r.stat()
	if err != nil {
		// A Secret that is being replaced can be missing for a moment: keep the certificate.
		return
	}
	if st == r.stamps || st == r.bad {
		return
	}
	c, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		r.bad = st
		if r.OnReload != nil {
			r.OnReload(fmt.Errorf("the changed TLS certificate does not load, the old one stays: %w", err))
		}
		return
	}
	r.cert, r.stamps, r.bad = &c, st, [2]stamp{}
	if r.OnReload != nil {
		r.OnReload(nil)
	}
}

// Config returns a TLS configuration that serves the certificate of r.
func (r *Reloader) Config() *tls.Config {
	return &tls.Config{GetCertificate: r.GetCertificate, MinVersion: tls.VersionTLS12}
}
