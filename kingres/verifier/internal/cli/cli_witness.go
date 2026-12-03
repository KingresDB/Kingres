// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/checkpoint"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/merkle"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/signednote"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

// The witness policy in the commands (design phase8-multinode-ledger.md 3.3, 5.1, 18; ADR 0033).
//
// Every command that verifies the checkpoint of a log with a trust file does it in logInputs.verifyNote, and that function applies the
// policy of the trust file when it has one, so a command cannot forget it. When the file has a policy, a checkpoint with fewer than k
// valid cosignatures (stripped, below the threshold, stale, dated in the future) is a failed verification at the step "witnesses",
// exit status 1, like a bad signature. When the file has no policy the verifier only says that witnesses were not checked, and the exit
// status is unchanged. The flags (registered by addWitnessFlags on the commands that check a checkpoint) only tune this:
//
//	--require-witnesses  fail when the trust file has no witness policy
//	--max-age DURATION   replace max_cosignature_age of the policy
//	--as-of TIME|cosigned judge the age at TIME (a stored bundle), or not at all ("cosigned": as of the newest cosignature)

// witOpts are the flags as given.
type witOpts struct {
	require     bool
	maxAge      string
	asOf        string
	maxAgeGiven bool
	asOfGiven   bool
	// the notary flags (cli_notary.go)
	notaryProof   string
	requireNotary bool
	successorPath string
}

// addWitnessFlags registers the three flags on a command.
func addWitnessFlags(fs *flag.FlagSet) {
	fs.Bool("require-witnesses", false, "fail unless the trust file has a witness policy (and the checkpoint meets it)")
	fs.String("max-age", "", "replace max_cosignature_age of the witness policy (a duration such as 24h); the policy is still required to be met")
	fs.String("as-of", "", "judge the cosignatures as of this time (RFC 3339), for a stored bundle: the age rule applies at that time and no cosignature may be dated later; \"cosigned\": as of the newest cosignature, the age is not judged. The output says that freshness was not checked")
	addNotaryFlags(fs)
}

// witOf reads the witness flags of a parsed flag set (zero when the command has none of them).
func witOf(fs *flag.FlagSet) witOpts {
	var o witOpts
	if f := fs.Lookup("require-witnesses"); f != nil {
		o.require = f.Value.String() == "true"
	}
	if f := fs.Lookup("max-age"); f != nil {
		o.maxAge = f.Value.String()
	}
	if f := fs.Lookup("as-of"); f != nil {
		o.asOf = f.Value.String()
	}
	if f := fs.Lookup("notary-proof"); f != nil {
		o.notaryProof = f.Value.String()
	}
	if f := fs.Lookup("successor-proof"); f != nil {
		o.successorPath = f.Value.String()
	}
	if f := fs.Lookup("require-notary"); f != nil {
		o.requireNotary = f.Value.String() == "true"
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "max-age":
			o.maxAgeGiven = true
		case "as-of":
			o.asOfGiven = true
		}
	})
	return o
}

// witMode is witOpts parsed.
type witMode struct {
	require       bool
	notaryProof   string
	requireNotary bool
	successorPath string
	maxAge        time.Duration // 0: the policy's
	asOf          *time.Time
	cosigned      bool
}

func (o witOpts) parse() (witMode, error) {
	m := witMode{require: o.require, notaryProof: o.notaryProof, requireNotary: o.requireNotary, successorPath: o.successorPath}
	if o.maxAgeGiven {
		d, err := time.ParseDuration(o.maxAge)
		if err != nil || d <= 0 || d > witness.MaxAgeLimit {
			return m, fmt.Errorf("--max-age %q is not a duration between 1s and %s (for example 24h)", o.maxAge, witness.MaxAgeLimit)
		}
		m.maxAge = d
	}
	if o.asOfGiven {
		switch {
		case o.asOf == "cosigned":
			m.cosigned = true
		default:
			t, err := time.Parse(time.RFC3339, o.asOf)
			if err != nil || strings.Contains(o.asOf, ",") {
				return m, fmt.Errorf("--as-of %q is not an RFC 3339 time or the word cosigned", o.asOf)
			}
			t = t.UTC()
			m.asOf = &t
		}
	}
	return m, nil
}

// epochNotes says what the extension lines of a checkpoint say about epochs (witness.ParseExtensions).
func epochNotes(cp *checkpoint.Checkpoint) []string {
	info, err := witness.ParseExtensions(cp.Extensions)
	if err != nil {
		return []string{"the checkpoint has an epoch or closes line that is not valid, and it is not interpreted: " + err.Error()}
	}
	if info.Epoch < 2 {
		return nil
	}
	n := fmt.Sprintf("epoch %d claimed by this checkpoint (UNVERIFIED here: nothing in this run checks the closing statement or that any witness recorded it)", info.Epoch)
	if c := info.Closes; c != nil {
		n += fmt.Sprintf("; it says it succeeds %s, closed at size %d with root %x", c.Old, c.Size, c.Root)
	}
	return []string{n + ". An epoch change is visible and counted, not prevented: history above the closing size of the old log is declared lost"}
}

// judgeWitnesses applies the witness policy of the trust file to a checkpoint note whose log signature was verified. It returns the
// notes to print, and an error (checkpoint.Error, step "witnesses") when the policy is not met.
func (in *logInputs) judgeWitnesses(note []byte, cp *checkpoint.Checkpoint) ([]string, error) {
	notes := epochNotes(cp)
	pol := in.trust.Witness
	if pol == nil {
		if in.wit.require {
			return notes, &checkpoint.Error{Step: "witnesses", Err: errors.New("--require-witnesses was given and the trust file has no witness_policy")}
		}
		return append(notes, "witnesses: not checked, the trust file has no witness_policy (without witnesses or a monitor a signer can show different histories to different verifiers, and an older genuine checkpoint verifies)"), nil
	}
	if in.spec.kind == "chain" {
		// The publisher asks the witnesses about the aggregate log only (design 5.1, L-3): the aggregate commits to the head of every chain
		// log, and a chain checkpoint carries no cosignatures. A command that judges a chain log on its own would report success for a
		// checkpoint nobody witnessed, so it fails; a check of a publication (aggregate, bundle, proof) opens the chain as a part of it
		// and the aggregate that covers it is judged in the same run (a bundle insists on one).
		if !in.covered {
			return notes, &checkpoint.Error{Step: "witnesses", Err: errors.New("not witnessed: the witnesses follow the aggregate log, not a chain log, so the witness policy cannot judge this chain checkpoint on its own; verify the aggregate log that commits to it (kingres-verify aggregate, or bundle verify)")}
		}
		return append(notes, "witnesses: not applied to this chain log, which witnesses do not follow; the cosigned aggregate log of this run commits to its head"), nil
	}
	n, err := signednote.Parse(note)
	if err != nil {
		return notes, &checkpoint.Error{Step: "witnesses", Err: err}
	}
	p := pol.Policy
	if in.wit.maxAge > 0 {
		p.MaxAge = in.wit.maxAge
	}
	var o witness.Outcome
	var how string
	switch {
	case in.wit.cosigned:
		ref, ok := p.Newest(n)
		if !ok {
			ref = in.now
		}
		o = p.EvaluateAsOf(n, ref, false)
		how = fmt.Sprintf("verified as of %s, the newest cosignature; not checked for freshness (the age of the cosignatures was not judged)", timeText(ref))
	case in.wit.asOf != nil:
		o = p.EvaluateAsOf(n, *in.wit.asOf, true)
		how = fmt.Sprintf("verified as of %s (--as-of); not checked for freshness: the age was judged at that time, not now", timeText(*in.wit.asOf))
	default:
		o = p.Evaluate(n, in.now, true)
		how = fmt.Sprintf("freshness checked at %s: a cosignature counts if it is at most %s old", timeText(in.now), p.MaxAge)
	}
	valid := len(o.Cosignatures)
	line := fmt.Sprintf("witnesses: %d listed, %d valid, %d independent; %d count toward the threshold of %d; %s", len(p.Witnesses), valid, o.Independent, o.Counted, p.Threshold, how)
	notes = append(notes, line)
	if o.Newest > 0 {
		notes = append(notes, "newest cosignature found: "+timeText(time.Unix(o.Newest, 0)))
	}
	notes = append(notes, pol.Warnings...)
	for _, w := range o.Wrong {
		notes = append(notes, fmt.Sprintf("a line of the witness %q does not verify and counts for nothing", w))
	}
	if o.Counted > 0 && o.Independent == 0 {
		notes = append(notes, "no independent witness: none of the witnesses that counted is marked independent_of_log_operator in your trust file, so these cosignatures do not constrain whoever runs the log if that party also runs the witnesses")
	}
	if o.SkewWarning {
		notes = append(notes, fmt.Sprintf("the cosignature times of the witnesses differ by %s, more than max_cosignature_skew: a witness may have a wrong clock (the time is the only freshness signal)", o.Spread))
	}
	oldest := int64(0)
	for _, c := range o.Cosignatures {
		if !c.Stale && !c.Future && (oldest == 0 || c.Time < oldest) {
			oldest = c.Time
		}
	}
	if o.Met && in.spec.kind == "aggregate" && in.pub != nil && oldest > 0 {
		// the time of the cosignatures of a successor says when its closing statement was in force (finding N16)
		if info, perr := witness.ParseExtensions(cp.Extensions); perr == nil && info.Closes != nil {
			if in.pub.closeAt == nil {
				in.pub.closeAt = map[string]int64{}
			}
			in.pub.closeAt[info.Closes.Old] = oldest
		}
	}
	if !o.Met {
		err := &checkpoint.Error{Step: "witnesses", Err: errors.New(o.Reason())}
		if in.spec.kind == "aggregate" && in.pub != nil && in.pub.deferWitness {
			if in.pub.deferred == nil {
				in.pub.deferred = map[string]deferredLog{}
			}
			in.pub.deferred[cp.Origin] = deferredLog{err: err, size: cp.Size, root: cp.Root, in: in}
			return append(notes, "witnesses: this aggregate log does not meet the policy ("+o.Reason()+"); it is accepted only if a witnessed aggregate log of this run names it as closed by an epoch change, which is decided at the end of the run"), nil
		}
		return notes, err
	}
	return notes, nil
}

// witnessNotePrefixes are the notes monitor copies from its sub-runs.
func witnessNote(s string) bool {
	return strings.HasPrefix(s, "witnesses:") || strings.HasPrefix(s, "no independent witness") || strings.HasPrefix(s, "epoch ") ||
		strings.HasPrefix(s, "newest cosignature") || strings.HasPrefix(s, "the cosignature times")
}

// runWitness is the command "witness": check a checkpoint file against the witness policy of the trust file.
func (e *env) runWitness(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(e.stdout, "Usage: kingres-verify witness check NOTE_FILE --trust FILE --log chain:<id>:e<N>|aggregate:<id> [--max-age D] [--as-of TIME|cosigned] [--now TIME] [--json]\n\n"+
			"  check   verify the checkpoint in NOTE_FILE (its log signature and the cosignatures of the witnesses in the\n"+
			"          witness_policy of the trust file) and print the outcome: how many witnesses are listed, valid and\n"+
			"          independent, the newest cosignature, the epoch. A trust file without a witness_policy fails here\n"+
			"          (the same as checkpoint --note FILE --require-witnesses).\n\n"+
			"Exit status: 0 verified, 1 verification failed (step witnesses: below the threshold, stripped, stale), 2 usage or input error.\n")
		if len(args) == 0 {
			return exit(ExitUsage)
		}
		return exit(ExitOK)
	}
	if args[0] != "check" {
		fmt.Fprintf(e.stderr, "kingres-verify witness: unknown subcommand %s, expected check\n", untrusted(fmt.Sprintf("%q", args[0])))
		return exit(ExitUsage)
	}
	rest := args[1:]
	// the note file is the first argument that is not a flag or the value of one: the checkpoint command takes it as --note
	var out []string
	file := ""
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if strings.HasPrefix(a, "-") && a != "-" {
			out = append(out, a)
			if !strings.Contains(a, "=") && a != "--json" && a != "-json" && i+1 < len(rest) {
				out = append(out, rest[i+1])
				i++
			}
			continue
		}
		if file != "" {
			fmt.Fprintln(e.stderr, "kingres-verify witness check: expected one checkpoint file")
			return exit(ExitUsage)
		}
		file = a
	}
	if file == "" {
		fmt.Fprintln(e.stderr, "kingres-verify witness check: missing the checkpoint file")
		return exit(ExitUsage)
	}
	return e.runCheckpoint(append(out, "--note", file, "--require-witnesses"))
}

// nowOfEnv is nowOf for a command run by this env: a sub-run of monitor carries the fact that the aggregate is polled in the same run.
func (e *env) nowOfEnv(fs *flag.FlagSet, val *string) nowArg {
	a := nowOf(fs, val)
	a.chainCovered = e.chainCovered
	return a
}

// noteClosedOrigins remembers the origin that a checkpoint of an aggregate log that passed the witness policy says it closes (the line
// closes of an epoch change). Only checkpoints that passed are asked: the witnesses cosign epoch lines only for a successor whose closing
// statement they recorded, so a claim that k witnesses cosigned is not the operator's alone.
func (p *pubInputs) noteClosedOrigins(cp *checkpoint.Checkpoint) {
	info, err := witness.ParseExtensions(cp.Extensions)
	if err != nil || info.Closes == nil {
		return
	}
	if p.closedOrigins == nil {
		p.closedOrigins = map[string]witness.Closing{}
	}
	c := *info.Closes
	c.New, c.Epoch = cp.Origin, info.Epoch // the log that carries the line is the successor
	p.closedOrigins[info.Closes.Old] = c
}

// checkClosingStatement checks the signed closing statement of a deferred (closed) aggregate log when the bundle holds one (the file
// epoch-closing beside its checkpoint; finding N5): it is signed under the old origin by a key of the trust file for that log, it names the old
// origin, and its head, successor and epoch equal the closes line of the witnessed successor. A statement that does not check fails the run;
// none in the bundle is a note, since the cosigned closes line of the successor is what the decision rests on. note says what was checked.
func checkClosingStatement(d deferredLog, origin string, c witness.Closing, closeAt int64) (note string, err error) {
	if d.in == nil {
		return "", nil
	}
	raw, rerr := d.in.readPublished(pubFileClosing, signednote.MaxNoteSize)
	if rerr != nil {
		var pe *pubError
		if errors.As(rerr, &pe) && pe.kind == pubAbsent {
			return "the bundle holds no signed closing statement for " + origin + " (epoch-closing): the cluster's signature on the closing of this log was not checked, only the cosigned closes line of its successor", nil
		}
		return "", fmt.Errorf("the signed closing statement of %s cannot be read: %w", origin, rerr)
	}
	// the keys that could sign when the statement was made, not only those that may sign now: a key retired or expired since still verifies a
	// good statement (finding N16); a key revoked in the trust file never does. The time is the oldest counted cosignature of the successor.
	at := d.in.now
	if closeAt > 0 {
		at = time.Unix(closeAt, 0)
	}
	keys, _, kerr := d.in.trust.SignerKeys(origin, at)
	if kerr != nil {
		return "", fmt.Errorf("the signed closing statement of %s: %w", origin, kerr)
	}
	lg := &witness.Log{Origin: origin}
	for _, k := range keys {
		lg.Keys = append(lg.Keys, ed25519.PublicKey(k.Public))
	}
	if verr := witness.VerifyLogNote(lg, raw); verr != nil {
		return "", fmt.Errorf("the signed closing statement of %s is not signed under the name of that log by a key of the trust file: %w", origin, verr)
	}
	text, terr := witness.NoteText(raw)
	if terr != nil {
		return "", fmt.Errorf("the signed closing statement of %s: %w", origin, terr)
	}
	st, perr := witness.ParseClosing(text)
	if perr != nil {
		return "", fmt.Errorf("the signed closing statement of %s: %w", origin, perr)
	}
	if st.Old != origin || st.Size != c.Size || st.Root != c.Root || st.New != c.New || (c.Epoch != 0 && st.Epoch != c.Epoch) {
		return "", fmt.Errorf("the signed closing statement of %s names %s at size %d with root %x, closing into %s as epoch %d, and the cosigned successor says it closes %s at size %d with root %x as %s (epoch %d): the head the cluster signed is not the head the witnesses recorded",
			origin, st.Old, st.Size, st.Root[:8], st.New, st.Epoch, c.Old, c.Size, c.Root[:8], c.New, c.Epoch)
	}
	return "the signed closing statement of " + origin + " (epoch-closing) verifies under a key of the trust file and names exactly the head, the successor and the epoch of the cosigned closes line", nil
}

// pubFileClosing is the file of a closed aggregate log that holds its signed closing statement (ledgerpub.EpochClosingFile).
const pubFileClosing = "epoch-closing"

// settleDeferred is the end of a run that deferred aggregate logs: each one that does not meet the policy must be named, with its exact size and root, as closed by a
// witnessed aggregate log of the run, else the run fails at the step witnesses with the reason the policy gave.
func (p *pubInputs) settleDeferred() (notes []string, err error) {
	origins := make([]string, 0, len(p.deferred))
	for o := range p.deferred {
		origins = append(origins, o)
	}
	sort.Strings(origins)
	for _, o := range origins {
		c, named := p.closedOrigins[o]
		d := p.deferred[o]
		if !named {
			return notes, &checkpoint.Error{Step: "witnesses", Err: fmt.Errorf("%s: %w", o, d.err)}
		}
		// Naming the origin is not enough: the witnesses recorded the closing statement for ONE head, and only a checkpoint equal to it
		// is covered by that record. A fork, a rewrite, a shorter log (this run carries no consistency proof to the closed head) and a
		// longer one (the tail the epoch change declared lost) are the old log the witnesses exist to stop.
		if d.size != c.Size || d.root != c.Root {
			return notes, &checkpoint.Error{Step: "witnesses", Err: fmt.Errorf("%s: a witnessed aggregate log of this run says it closed this origin at size %d with root %x, and the checkpoint of the bundle has size %d and root %x, so the witnesses did not record it: %w", o, c.Size, c.Root[:8], d.size, d.root[:8], d.err)}
		}
		cn, cerr := checkClosingStatement(d, o, c, p.closeAt[o])
		if cerr != nil {
			return notes, &checkpoint.Error{Step: "witnesses", Err: cerr}
		}
		if cn != "" {
			notes = append(notes, "witnesses: "+cn)
		}
		notes = append(notes, "witnesses: the aggregate log "+o+" does not meet the policy at its head and is accepted because a witnessed aggregate log of this run says it closed it by an epoch change at exactly this size and root (the head the witnesses recorded); the tail above it that the epoch change declared lost is not in this log")
	}
	return notes, nil
}

// deferredLog is an aggregate log that did not meet the policy at its head: the error, and the checkpoint that was judged.
type deferredLog struct {
	err  error
	size uint64
	root merkle.Hash
	// in reads the other files of the log (its signed closing statement)
	in *logInputs
}
