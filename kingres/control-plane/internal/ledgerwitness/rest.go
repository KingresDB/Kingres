// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerwitness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

// Statement is the sentence the console shows next to the counts of the witnesses: what they prove and what they do not.
const Statement = "A witness is a separate service that cosigns a checkpoint only if it extends the one it cosigned before, so a history that was rewritten, " +
	"restored from an old backup or shown differently to different people is refused and the refusal can be shown. Witnesses run by the operator of this " +
	"cluster or by the project are one trust domain with the operator: they show that the mechanism works, and they do not protect against that operator. " +
	"Only witnesses that are independent of the operator, and a threshold of more than half of them, give an auditor protection against a split view."

// storeErr maps the errors of the store to the problems of the contract.
func storeErr(err error) error {
	var p *problem.Problem
	switch {
	case errors.As(err, &p):
		return p
	case errors.Is(err, scheduler.ErrDeposed):
		return problem.New(problem.ServiceUnavailable, "This server is no longer the manager leader; try again.").WithRetryAfter(5)
	case errors.Is(err, ErrNotFound):
		return problem.New(problem.NotFound, "No such witness.")
	case errors.Is(err, ErrExists):
		return problem.New(problem.AlreadyExists, "A witness with this name or this key exists.")
	case errors.Is(err, ErrConflict):
		return problem.New(problem.OptimisticLockFail, "The witness was changed meanwhile; read it again.")
	}
	return err
}

func fieldErr(field, msg, code string) error {
	return problem.Validation("The request is not valid.", problem.FieldError{Field: field, Message: msg, Code: code})
}

// checkURL validates the URL of a witness: https, or http for a loopback address written as an IP (a witness on the same host or a test); a host
// name, a port, a path prefix; no user, query or fragment. It returns the URL without a trailing slash.
func checkURL(field, raw string, allowPrivate bool) (string, error) {
	if len(raw) > 512 {
		return "", fieldErr(field, "at most 512 characters", "too_long")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return "", fieldErr(field, "not a URL with a host", "invalid_url")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", fieldErr(field, "no user, query or fragment is allowed", "invalid_url")
	}
	if a, perr := netip.ParseAddr(u.Hostname()); perr == nil && !allowPrivate && PrivateAddr(a) {
		return "", fieldErr(field, "a loopback, private, link-local or unspecified address is not allowed (KINGRES_LEDGER_WITNESS_ALLOW_PRIVATE lets the daemon allow them)", "private_address")
	}
	switch u.Scheme {
	case "https":
	case "http":
		a, perr := netip.ParseAddr(u.Hostname())
		if perr != nil || !a.IsLoopback() || !allowPrivate {
			return "", fieldErr(field, "http is allowed only for a loopback IP address and only where the daemon allows private addresses (KINGRES_LEDGER_WITNESS_ALLOW_PRIVATE); use https", "insecure_url")
		}
	default:
		return "", fieldErr(field, "the scheme is https", "invalid_url")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func checkLabel(field, v string, min int) error {
	if len(v) < min || len(v) > 63 {
		return fieldErr(field, fmt.Sprintf("%d to 63 characters", min), "invalid_length")
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return fieldErr(field, "no control characters", "invalid_character")
		}
	}
	return nil
}

func checkOperator(v string) error {
	if len(v) > 200 {
		return fieldErr("/operator", "at most 200 characters", "too_long")
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return fieldErr("/operator", "no control characters", "invalid_character")
		}
	}
	return nil
}

// apiRow builds the API view of a witness from its row and its states.
func apiRow(r Row, states []State, newest map[int64]int64) api.LedgerWitness {
	w := api.LedgerWitness{ID: r.ID, Name: r.Name, SubmissionURL: r.SubmissionURL, MonitorURL: r.MonitorURL, VKey: r.VKey, Operator: r.Operator,
		IndependentOfLogOperator: r.Independent, Enabled: r.Enabled}
	var refused, errText string
	var lag int64
	var last time.Time
	var attempt *time.Time
	for _, st := range states {
		if st.WitnessID != r.ID {
			continue
		}
		if st.CosignedSize > w.LastCosignedSize {
			w.LastCosignedSize = st.CosignedSize
		}
		if t := time.Unix(st.CosignedAt, 0).UTC(); st.CosignedAt > 0 && t.After(last) {
			last = t
		}
		if st.Refused && refused == "" {
			refused = st.Refusal
		}
		if st.LastError != "" && (attempt == nil || st.LastAttemptAt != nil && st.LastAttemptAt.After(*attempt)) {
			errText, attempt = st.LastError, st.LastAttemptAt
		}
		if d := newest[st.LogID] - st.CosignedSize; d > lag {
			lag = d
		}
	}
	w.LagSize = lag
	if !last.IsZero() {
		w.LastCosignedAt = &last
	}
	if errText != "" {
		w.LastError = &errText
	}
	if refused != "" {
		w.Refusal = &refused
	}
	switch {
	case refused != "":
		w.Status = "refused"
	case errText != "":
		w.Status = "unreachable"
	case w.LastCosignedSize == 0:
		w.Status = "never"
	case lag > 0:
		w.Status = "lagging"
	default:
		w.Status = "ok"
	}
	return w
}

func apiSettings(s Settings) api.LedgerWitnessSettings {
	return api.LedgerWitnessSettings{Threshold: s.Threshold, MaxCosignatureAgeSeconds: s.MaxAgeSeconds, MaxCosignatureSkewSeconds: s.MaxSkewSeconds, AssumedColluding: s.AssumedColluding}
}

// List is listLedgerWitnesses.
func (s *Service) List(ctx context.Context) (api.LedgerWitnessList, error) {
	out := api.LedgerWitnessList{Items: []api.LedgerWitness{}}
	rows, err := s.cfg.Store.Witnesses(ctx)
	if err != nil {
		return out, storeErr(err)
	}
	set, err := s.cfg.Store.Settings(ctx)
	if err != nil {
		return out, storeErr(err)
	}
	states, err := s.cfg.Store.States(ctx)
	if err != nil {
		return out, storeErr(err)
	}
	works, err := s.aggregates(ctx)
	if err != nil {
		return out, storeErr(err)
	}
	newest := map[int64]int64{}
	for _, w := range works {
		newest[w.log.ID] = w.cp.Size
	}
	sum := api.LedgerWitnessSummary{Listed: len(rows), Warnings: []string{}, Statement: Statement}
	for _, r := range rows {
		out.Items = append(out.Items, apiRow(r, states, newest))
		if r.Enabled {
			sum.Enabled++
			if r.Independent {
				sum.Independent++
			}
		}
	}
	out.Settings = apiSettings(set)
	sum.PolicyValid = true
	if set.Threshold > 0 {
		pol, perr := policyOf(rows, set)
		var warns []string
		if perr == nil {
			warns, perr = pol.Validate()
		}
		if perr != nil {
			sum.PolicyValid = false
			t := perr.Error()
			sum.PolicyError = &t
		} else if len(warns) > 0 {
			sum.Warnings = warns
		}
	}
	out.Summary = sum
	return out, nil
}

// checkPolicy refuses a set of witnesses and settings that the verifier would not accept as a policy. A threshold of 0 is no policy.
func checkPolicy(rows []Row, set Settings) error {
	if set.Threshold == 0 {
		return nil
	}
	pol, err := policyOf(rows, set)
	if err == nil {
		_, err = pol.Validate()
	}
	if err != nil {
		return problem.New(problem.LedgerWitnessPolicyInvalid, "The witness policy would not be valid: "+err.Error())
	}
	return nil
}

func (s *Service) shape(in api.LedgerWitnessCreate) (Row, witness.Cosigner, error) {
	var r Row
	if err := checkLabel("/name", in.Name, 1); err != nil {
		return r, witness.Cosigner{}, err
	}
	sub, err := checkURL("/submissionUrl", in.SubmissionURL, s.cfg.AllowPrivate)
	if err != nil {
		return r, witness.Cosigner{}, err
	}
	var mon *string
	if in.MonitorURL != nil && *in.MonitorURL != "" {
		m, err := checkURL("/monitorUrl", *in.MonitorURL, s.cfg.AllowPrivate)
		if err != nil {
			return r, witness.Cosigner{}, err
		}
		mon = &m
	}
	if err := checkOperator(in.Operator); err != nil {
		return r, witness.Cosigner{}, err
	}
	c, err := witness.ParseVKey(strings.TrimSpace(in.VKey))
	if err != nil {
		return r, c, fieldErr("/vkey", err.Error(), "invalid_vkey")
	}
	r = Row{Name: in.Name, SubmissionURL: sub, MonitorURL: mon, VKey: c.VKey(), Operator: in.Operator, Independent: in.IndependentOfLogOperator, Enabled: in.Enabled}
	return r, c, nil
}

// Add is addLedgerWitness.
func (s *Service) Add(ctx context.Context, actor string, in api.LedgerWitnessCreate) (api.LedgerWitness, error) {
	r, _, err := s.shape(in)
	if err != nil {
		return api.LedgerWitness{}, err
	}
	r.CreatedBy = actor
	term, err := s.term()
	if err != nil {
		return api.LedgerWitness{}, err
	}
	rows, err := s.cfg.Store.Witnesses(ctx)
	if err != nil {
		return api.LedgerWitness{}, storeErr(err)
	}
	if len(rows) >= witness.MaxWitnesses {
		return api.LedgerWitness{}, fieldErr("/name", fmt.Sprintf("at most %d witnesses can be listed", witness.MaxWitnesses), "too_many")
	}
	set, err := s.cfg.Store.Settings(ctx)
	if err != nil {
		return api.LedgerWitness{}, storeErr(err)
	}
	if r.Enabled {
		if err := checkPolicy(append(rows, r), set); err != nil {
			return api.LedgerWitness{}, err
		}
	}
	made, err := s.cfg.Store.Create(ctx, term, r)
	if err != nil {
		return api.LedgerWitness{}, storeErr(err)
	}
	return apiRow(made, nil, nil), nil
}

// Update is updateLedgerWitness.
func (s *Service) Update(ctx context.Context, id int64, in api.LedgerWitnessUpdate) (api.LedgerWitness, error) {
	term, err := s.term()
	if err != nil {
		return api.LedgerWitness{}, err
	}
	old, err := s.cfg.Store.Witness(ctx, id)
	if err != nil {
		return api.LedgerWitness{}, storeErr(err)
	}
	n := old
	if in.Name != nil {
		if err := checkLabel("/name", *in.Name, 1); err != nil {
			return api.LedgerWitness{}, err
		}
		n.Name = *in.Name
	}
	if in.SubmissionURL != nil {
		u, err := checkURL("/submissionUrl", *in.SubmissionURL, s.cfg.AllowPrivate)
		if err != nil {
			return api.LedgerWitness{}, err
		}
		n.SubmissionURL = u
	}
	if in.MonitorURL != nil {
		if *in.MonitorURL == "" {
			n.MonitorURL = nil
		} else {
			m, err := checkURL("/monitorUrl", *in.MonitorURL, s.cfg.AllowPrivate)
			if err != nil {
				return api.LedgerWitness{}, err
			}
			n.MonitorURL = &m
		}
	}
	if in.Operator != nil {
		if err := checkOperator(*in.Operator); err != nil {
			return api.LedgerWitness{}, err
		}
		n.Operator = *in.Operator
	}
	if in.IndependentOfLogOperator != nil {
		n.Independent = *in.IndependentOfLogOperator
	}
	if in.Enabled != nil {
		n.Enabled = *in.Enabled
	}
	if n.Enabled && !old.Enabled {
		rows, err := s.cfg.Store.Witnesses(ctx)
		if err != nil {
			return api.LedgerWitness{}, storeErr(err)
		}
		set, err := s.cfg.Store.Settings(ctx)
		if err != nil {
			return api.LedgerWitness{}, storeErr(err)
		}
		for i := range rows {
			if rows[i].ID == id {
				rows[i] = n
			}
		}
		if err := checkPolicy(rows, set); err != nil {
			return api.LedgerWitness{}, err
		}
	}
	made, err := s.cfg.Store.Update(ctx, term, n, old.Revision)
	if err != nil {
		return api.LedgerWitness{}, storeErr(err)
	}
	return s.one(ctx, made)
}

func (s *Service) one(ctx context.Context, r Row) (api.LedgerWitness, error) {
	states, err := s.cfg.Store.States(ctx)
	if err != nil {
		return api.LedgerWitness{}, storeErr(err)
	}
	works, err := s.aggregates(ctx)
	if err != nil {
		return api.LedgerWitness{}, storeErr(err)
	}
	newest := map[int64]int64{}
	for _, w := range works {
		newest[w.log.ID] = w.cp.Size
	}
	return apiRow(r, states, newest), nil
}

// Remove is removeLedgerWitness: the witness, its states and its cosignatures are deleted. The cosignatures that auditors hold in bundles stay valid.
func (s *Service) Remove(ctx context.Context, id int64) error {
	term, err := s.term()
	if err != nil {
		return err
	}
	if err := s.cfg.Store.Delete(ctx, term, id); err != nil {
		return storeErr(err)
	}
	s.succeeded(Row{ID: id})
	return nil
}

// UpdateSettings is updateLedgerWitnessSettings.
func (s *Service) UpdateSettings(ctx context.Context, in api.LedgerWitnessSettingsUpdate) (api.LedgerWitnessSettings, error) {
	term, err := s.term()
	if err != nil {
		return api.LedgerWitnessSettings{}, err
	}
	set, err := s.cfg.Store.Settings(ctx)
	if err != nil {
		return api.LedgerWitnessSettings{}, storeErr(err)
	}
	bound := func(field string, v *int, min, max int, dst *int) error {
		if v == nil {
			return nil
		}
		if *v < min || *v > max {
			return fieldErr(field, fmt.Sprintf("%d to %d", min, max), "out_of_range")
		}
		*dst = *v
		return nil
	}
	for _, e := range []error{
		bound("/threshold", in.Threshold, 0, witness.MaxWitnesses, &set.Threshold),
		bound("/maxCosignatureAgeSeconds", in.MaxCosignatureAgeSeconds, 60, 366*86400, &set.MaxAgeSeconds),
		bound("/maxCosignatureSkewSeconds", in.MaxCosignatureSkewSeconds, 1, 86400, &set.MaxSkewSeconds),
		bound("/assumedColluding", in.AssumedColluding, 0, witness.MaxWitnesses, &set.AssumedColluding),
	} {
		if e != nil {
			return api.LedgerWitnessSettings{}, e
		}
	}
	rows, err := s.cfg.Store.Witnesses(ctx)
	if err != nil {
		return api.LedgerWitnessSettings{}, storeErr(err)
	}
	if err := checkPolicy(rows, set); err != nil {
		return api.LedgerWitnessSettings{}, err
	}
	if err := s.cfg.Store.SetSettings(ctx, term, set); err != nil {
		return api.LedgerWitnessSettings{}, storeErr(err)
	}
	return apiSettings(set), nil
}

// PolicyNote is the text that goes with the policy the API gives.
const PolicyNote = "Put this member into the trust file of an auditor (kingres-verify reads it as it is) only for witnesses that the auditor has decided to trust. " +
	"The key of a witness should come to the auditor from the witness's operator, not from this cluster. independent_of_log_operator is a statement, " +
	"and the auditor is the one who makes it: the value here is what this cluster's operator says."

// Policy is getLedgerWitnessPolicy.
func (s *Service) Policy(ctx context.Context) (api.LedgerWitnessPolicy, error) {
	rows, err := s.cfg.Store.Witnesses(ctx)
	if err != nil {
		return api.LedgerWitnessPolicy{}, storeErr(err)
	}
	set, err := s.cfg.Store.Settings(ctx)
	if err != nil {
		return api.LedgerWitnessPolicy{}, storeErr(err)
	}
	if set.Threshold == 0 {
		return api.LedgerWitnessPolicy{}, problem.New(problem.LedgerWitnessPolicyInvalid, "The threshold is 0: no witness policy is set.")
	}
	pol, err := policyOf(rows, set)
	var warns []string
	if err == nil {
		warns, err = pol.Validate()
	}
	if err != nil {
		return api.LedgerWitnessPolicy{}, problem.New(problem.LedgerWitnessPolicyInvalid, "The witness policy is not valid: "+err.Error())
	}
	ws := []map[string]any{}
	for _, c := range pol.Witnesses {
		ws = append(ws, map[string]any{"name": c.Name, "key": c.VKey(), "operator": c.Operator, "independent_of_log_operator": c.Independent})
	}
	m := map[string]any{"witnesses": ws, "threshold": set.Threshold, "max_cosignature_age": fmt.Sprintf("%ds", set.MaxAgeSeconds),
		"max_cosignature_skew": fmt.Sprintf("%ds", set.MaxSkewSeconds)}
	if set.AssumedColluding > 0 {
		m["assumed_colluding"] = set.AssumedColluding
	}
	raw, err := json.MarshalIndent(m, "  ", "  ")
	if err != nil {
		return api.LedgerWitnessPolicy{}, err
	}
	if warns == nil {
		warns = []string{}
	}
	return api.LedgerWitnessPolicy{WitnessPolicy: m, Member: "\"witness_policy\": " + string(raw), Warnings: warns, Note: PolicyNote}, nil
}

// ForAggregate gives what getLedgerAggregate adds for the checkpoint of a log at a size: the cosignatures with the witness's name as the operator
// listed it, and what they add up to under the settings. Both are empty when the cluster lists no witness.
func (s *Service) ForAggregate(ctx context.Context, logID, size int64, note []byte) ([]api.LedgerWitnessCosignature, *api.LedgerAggregateWitnesses, error) {
	rows, err := s.cfg.Store.Witnesses(ctx)
	if err != nil || len(rows) == 0 {
		return nil, nil, err
	}
	set, err := s.cfg.Store.Settings(ctx)
	if err != nil {
		return nil, nil, err
	}
	cs, err := s.cfg.Store.Cosignatures(ctx, logID, size)
	if err != nil {
		return nil, nil, err
	}
	byID := map[int64]Row{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	sum := &api.LedgerAggregateWitnesses{Threshold: set.Threshold}
	var lines []witness.Cosignature
	list := []api.LedgerWitnessCosignature{}
	for _, c := range cs {
		r, ok := byID[c.WitnessID]
		if !ok {
			continue
		}
		list = append(list, api.LedgerWitnessCosignature{Witness: r.Name, Time: time.Unix(c.Time, 0).UTC(), Independent: r.Independent, Valid: true})
		lines = append(lines, witness.Cosignature{Name: c.Name, ID: c.KeyID, Time: c.Time, Sig: c.Sig})
		sum.Cosigned++
		if t := time.Unix(c.Time, 0).UTC(); sum.Newest == nil || t.After(*sum.Newest) {
			sum.Newest = &t
		}
	}
	for _, r := range rows {
		if r.Enabled {
			sum.Listed++
		}
	}
	if set.Threshold > 0 {
		if pol, perr := policyOf(rows, set); perr == nil {
			if full, aerr := witness.Attach(note, lines); aerr == nil {
				if o, oerr := pol.EvaluateNote(full, s.now(), true); oerr == nil {
					sum.Counted, sum.Independent = o.Counted, o.Independent
				}
			}
		}
	}
	return list, sum, nil
}

// SourceOf is the CosignatureSource of the publication over a store: the stored cosignatures of a log at a size as the lines of the library.
func SourceOf(st Store) func(ctx context.Context, logID, size int64) ([]witness.Cosignature, error) {
	return func(ctx context.Context, logID, size int64) ([]witness.Cosignature, error) {
		cs, err := st.Cosignatures(ctx, logID, size)
		if err != nil {
			return nil, err
		}
		out := make([]witness.Cosignature, 0, len(cs))
		for _, c := range cs {
			out = append(out, witness.Cosignature{Name: c.Name, ID: c.KeyID, Time: c.Time, Sig: c.Sig})
		}
		return out, nil
	}
}

// PrivateAddr reports whether an address is one that a witness URL may not name unless the daemon allows it: loopback, private (RFC 1918,
// unique local), carrier-grade NAT, link-local, unspecified or multicast.
func PrivateAddr(a netip.Addr) bool {
	a = a.Unmap()
	if a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsUnspecified() || a.IsMulticast() {
		return true
	}
	return a.Is4() && netip.MustParsePrefix("100.64.0.0/10").Contains(a)
}
