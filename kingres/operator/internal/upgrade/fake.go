// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"context"
	"sync"
)

// Fake is the test double of phase 19's run. It records the requests it
// received and answers from fields that a test sets.
type Fake struct {
	mu sync.Mutex

	SupportedAnswer  bool
	PreflightReasons []string
	StartError       error
	CurrentRun       Run

	// Started holds every request that Start received, in order.
	Started []Request
}

// Supported returns SupportedAnswer.
func (f *Fake) Supported(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.SupportedAnswer, nil
}

// Preflight returns PreflightReasons.
func (f *Fake) Preflight(context.Context, Request) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.PreflightReasons, nil
}

// Start records the request.
func (f *Fake) Start(_ context.Context, r Request) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.StartError != nil {
		return "", f.StartError
	}
	f.Started = append(f.Started, r)
	return "run-1", nil
}

// Status returns CurrentRun.
func (f *Fake) Status(context.Context, string) (Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.CurrentRun, nil
}

var (
	_ Driver = Unsupported{}
	_ Driver = (*Fake)(nil)
)
