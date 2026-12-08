// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package bench

import (
	"errors"
	"math"
	"sort"
)

// Summary is the figure of one measurement over n repetitions: the median
// with the minimum and maximum (design 14.2). A figure never stands without
// its spread.
type Summary struct {
	N      int     `json:"n"`
	Median float64 `json:"median"`
	Min    float64 `json:"min"`
	Max    float64 `json:"max"`
	// Spread is (max - min) / median; zero when the median is zero.
	Spread float64 `json:"spread"`
}

// ErrNoData is returned when a statistic is asked of an empty sample.
var ErrNoData = errors.New("no data")

// Summarize computes the Summary of the repetitions.
func Summarize(v []float64) (Summary, error) {
	if len(v) == 0 {
		return Summary{}, ErrNoData
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	for _, x := range s {
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return Summary{}, errors.New("sample holds a value that is not finite")
		}
	}
	out := Summary{N: len(s), Min: s[0], Max: s[len(s)-1], Median: median(s)}
	if out.Median != 0 {
		out.Spread = (out.Max - out.Min) / math.Abs(out.Median)
	}
	return out, nil
}

func median(sorted []float64) float64 {
	n := len(sorted)
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

// Percentile returns the p-th percentile (0 < p <= 100) of the sample by the
// nearest-rank method. It does not interpolate, so a reported percentile is
// always a value that was observed.
func Percentile(v []float64, p float64) (float64, error) {
	if len(v) == 0 {
		return 0, ErrNoData
	}
	if !(p > 0 && p <= 100) {
		return 0, errors.New("percentile out of range")
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	rank := int(math.Ceil(p / 100 * float64(len(s))))
	if rank < 1 {
		rank = 1
	}
	return s[rank-1], nil
}

// PercentileAcrossRepetitions computes the percentile per repetition and then
// summarises the repetitions. It never pools the repetitions before taking the
// percentile (design 14.2).
func PercentileAcrossRepetitions(reps [][]float64, p float64) (Summary, error) {
	per := make([]float64, 0, len(reps))
	for _, r := range reps {
		x, err := Percentile(r, p)
		if err != nil {
			return Summary{}, err
		}
		per = append(per, x)
	}
	return Summarize(per)
}

// NoiseFactor is the multiple of the noise bound that a difference must
// exceed before it is reported (H2, H6, 14.2).
const NoiseFactor = 3.0

// Verdict is the outcome of a comparison.
type Verdict string

const (
	// Faster: A is better than B by the direction of the metric.
	Better Verdict = "better"
	Worse  Verdict = "worse"
	// NoDifference: the ranges overlap, touch, or the difference is within
	// NoiseFactor times the noise bound.
	NoDifference Verdict = "no difference shown"
	// NotQualified: the rig has no A/A bound for this workload class, so
	// no difference can be asserted (H6).
	NotQualified Verdict = "no difference cannot be asserted: not qualified"
)

// Compare compares the figure a with the figure b. noise is the A/A noise
// bound of the rig and workload class as a fraction (0.02 is two percent);
// qualified is false when the class has no bound. higherIsBetter is true for
// throughput and false for latency and elapsed time. The result is relative
// to a: Better means a is better than b.
func Compare(a, b Summary, noise float64, qualified, higherIsBetter bool) Verdict {
	if !qualified {
		return NotQualified
	}
	// Ranges that overlap or touch show no difference.
	if a.Max >= b.Min && b.Max >= a.Min {
		return NoDifference
	}
	ref := math.Abs(b.Median)
	if ref == 0 {
		ref = math.Abs(a.Median)
	}
	if ref == 0 {
		return NoDifference
	}
	if math.Abs(a.Median-b.Median)/ref <= NoiseFactor*noise {
		return NoDifference
	}
	aHigher := a.Median > b.Median
	if aHigher == higherIsBetter {
		return Better
	}
	return Worse
}
