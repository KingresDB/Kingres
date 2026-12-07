// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"context"
	"sync"
)

// Fake is the test double of kingresd's image run. It records the calls it received and answers from fields that a test sets (under Lock when the test changes them while a pass
// runs).
type Fake struct {
	mu sync.Mutex

	CapabilityAnswer Capability
	ReleaseAnswer    ReleaseState
	PreflightAnswer  Preflight
	StartError       error
	NextRunID        int64
	CurrentRunning   int64
	CurrentTarget    string
	// RunAnswer is what Run returns; RunError makes it fail (a server that does not answer).
	RunAnswer Run
	RunError  error

	// Started holds every request that Start received, in order; Fetched every version that Fetch received.
	Started []Request
	Fetched []string
	// Calls counts the calls by name.
	Calls map[string]int
}

func (f *Fake) call(name string) {
	if f.Calls == nil {
		f.Calls = map[string]int{}
	}
	f.Calls[name]++
}

// Lock and Unlock let a test change the answers while a pass runs.
func (f *Fake) Lock()   { f.mu.Lock() }
func (f *Fake) Unlock() { f.mu.Unlock() }

// Capability returns CapabilityAnswer.
func (f *Fake) Capability(context.Context) (Capability, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("Capability")
	return f.CapabilityAnswer, nil
}

// Release returns ReleaseAnswer.
func (f *Fake) Release(context.Context, string) (ReleaseState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("Release")
	return f.ReleaseAnswer, nil
}

// Fetch records the version.
func (f *Fake) Fetch(_ context.Context, v string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("Fetch")
	f.Fetched = append(f.Fetched, v)
	return nil
}

// Preflight returns PreflightAnswer.
func (f *Fake) Preflight(context.Context, string) (Preflight, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("Preflight")
	return f.PreflightAnswer, nil
}

// Start records the request and gives the run an id.
func (f *Fake) Start(_ context.Context, r Request) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("Start")
	if f.StartError != nil {
		return 0, f.StartError
	}
	f.Started = append(f.Started, r)
	if f.NextRunID == 0 {
		f.NextRunID = 7
	}
	f.CurrentRunning, f.CurrentTarget = f.NextRunID, r.TargetVersion
	return f.NextRunID, nil
}

// Run returns RunAnswer.
func (f *Fake) Run(context.Context, int64) (Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("Run")
	return f.RunAnswer, f.RunError
}

// CurrentRun returns the run that Start made, or CurrentRunning when a test set it.
func (f *Fake) CurrentRun(context.Context) (int64, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("CurrentRun")
	return f.CurrentRunning, f.CurrentTarget, nil
}

var (
	_ Driver = Unsupported{}
	_ Driver = (*Fake)(nil)
)
