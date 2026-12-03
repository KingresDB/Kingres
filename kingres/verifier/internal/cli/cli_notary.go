// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/checkpoint"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/trust"
	"github.com/KingresDB/Kingres/kingres/verifier/notaryproof"
)

// The notary policy in the commands (design phase8-multinode-ledger.md 5.2, 15 and 18; ADR 0033).
//
// With a notary_policy in the trust file, every aggregate log that a command judges (checkpoint, aggregate, bundle, monitor) must be covered by a
// notary proof: the registration of exactly that checkpoint (size and root) in the notary network whose validator set the auditor pinned. A proof
// is read from --notary-proof FILE, or from the file notary-proof.json beside the checkpoint of the log (a bundle carries one for each aggregate
// log). A missing proof, a proof of another validator set (the verifier says to refresh the pinned set), a pin older than the trust period, a
// block older than max_notary_age, a registered head that is not this checkpoint and a recorded equivocation are all failures at the step
// "notary", status 1, like a bad signature. Without a notary_policy the verifier only says that no notary was checked.
//
//	--notary-proof FILE  the proof for the log judged (for a bundle, put notary-proof.json beside each checkpoint instead)
//	--require-notary     fail when the trust file has no notary_policy

// notaryProofFile is the name of the proof file beside a checkpoint in a publication or bundle.
const notaryProofFile = "notary-proof.json"

func addNotaryFlags(fs *flag.FlagSet) {
	fs.String("notary-proof", "", "the notary proof (JSON) that covers the checkpoint; with a notary_policy in the trust file the default is notary-proof.json beside the checkpoint")
	fs.String("successor-proof", "", "the notary proof of the successor log, for a log that the notary closed (an epoch change): a check of the current state of a closed log fails without it")
	fs.Bool("require-notary", false, "fail unless the trust file has a notary_policy (and the checkpoint is covered by a proof that meets it)")
}

// judgeNotary applies the notary policy of the trust file to the checkpoint of this log.
func (in *logInputs) judgeNotary(cp *checkpoint.Checkpoint) ([]string, error) {
	pol := in.trust.Notary
	if pol == nil {
		if in.wit.requireNotary {
			return nil, &checkpoint.Error{Step: "notary", Err: errors.New("--require-notary was given and the trust file has no notary_policy")}
		}
		return []string{"notary: not checked, the trust file has no notary_policy (without a notary no one records that every organisation was shown the same history)"}, nil
	}
	if in.spec.kind == "chain" {
		if !in.covered {
			return nil, &checkpoint.Error{Step: "notary", Err: errors.New("not notarised: the notary registers the aggregate log, not a chain log, so the notary policy cannot judge this chain checkpoint on its own; verify the aggregate log that commits to it (kingres-verify aggregate, or bundle verify)")}
		}
		return []string{"notary: not applied to this chain log, which the notary does not register; the aggregate log of this run commits to its head"}, nil
	}
	var raw []byte
	var err error
	if in.wit.notaryProof != "" {
		raw, err = readArg(in.wit.notaryProof, notaryproof.MaxProofSize)
		if err != nil {
			return nil, &inputErr{err}
		}
	} else {
		raw, err = in.readPublished(notaryProofFile, notaryproof.MaxProofSize)
		if err != nil {
			var pe *pubError
			if errors.As(err, &pe) && pe.kind == pubAbsent {
				return nil, &checkpoint.Error{Step: "notary", Err: fmt.Errorf("no notary proof: the trust file has a notary_policy and nothing (no --notary-proof, no %s beside the checkpoint) shows that the notary registered this checkpoint", notaryProofFile)}
			}
			return nil, err
		}
	}
	p, err := notaryproof.Parse(raw)
	if err != nil {
		return nil, &checkpoint.Error{Step: "notary", Err: err}
	}
	reg, notes, err := verifyNotaryProof(p, pol, in.wit, in.now)
	if err != nil {
		return notes, &checkpoint.Error{Step: "notary", Err: err}
	}
	if reg.Origin != cp.Origin {
		return notes, &checkpoint.Error{Step: "notary", Err: fmt.Errorf("the proof is for the log %s, not for %s", reg.Origin, cp.Origin)}
	}
	root := base64.StdEncoding.EncodeToString(cp.Root[:])
	switch {
	case reg.Size == cp.Size && reg.Root == root:
		notes = append(notes, fmt.Sprintf("notary: this checkpoint (size %d) is the head the notary registered for %s", cp.Size, cp.Origin))
	case reg.Size > cp.Size:
		return notes, &checkpoint.Error{Step: "notary", Err: fmt.Errorf("the notary registered a later checkpoint of this log (size %d) than the one judged (size %d); a proof for this older checkpoint is not available, so verify the newer checkpoint", reg.Size, cp.Size)}
	case reg.Size < cp.Size:
		return notes, &checkpoint.Error{Step: "notary", Err: fmt.Errorf("the notary has registered only size %d of this log, this checkpoint has size %d: it is not (yet) recorded", reg.Size, cp.Size)}
	default:
		return notes, &checkpoint.Error{Step: "notary", Err: fmt.Errorf("the notary registered another root for size %d than this checkpoint has: two histories of the log", cp.Size)}
	}
	return notes, nil
}

// verifyNotaryProof verifies a proof against the policy with the time rules of the flags, and writes the notes that describe it.
func verifyNotaryProof(p *notaryproof.Proof, pol *trust.NotaryPolicy, w witMode, now time.Time) (*notaryproof.Registered, []string, error) {
	opt := notaryproof.Options{Now: now, MaxAge: pol.MaxAge}
	how := fmt.Sprintf("freshness checked at %s: the block may be at most %s old", timeText(now), pol.MaxAge)
	switch {
	case w.cosigned:
		opt.MaxAge = 0
		how = "not checked for freshness (--as-of cosigned: the age of the block was not judged)"
	case w.asOf != nil:
		opt.Now = *w.asOf
		how = fmt.Sprintf("verified as of %s (--as-of); not checked for freshness: the age was judged at that time, not now", timeText(*w.asOf))
	}
	reg, err := notaryproof.Verify(p, pol.Pin(), opt)
	if err != nil {
		return nil, nil, err
	}
	notes := []string{fmt.Sprintf("notary: chain %s, the state after block %d (block time %s) registers %s at size %d; validators holding %d of %d voting power signed; the pinned set dates from %s (trusted for %s); %s",
		p.ChainID, reg.StateHeight, timeText(reg.HeaderTime), reg.Origin, reg.Size, reg.SignedPower, reg.TotalPower, timeText(pol.PinnedAt), pol.TrustPeriod, how)}
	if !pol.Independent {
		notes = append(notes, "no independent validator: the notary_policy of your trust file does not say that the validators are independent of the operator of the log, so this proof shows that the notary mechanism recorded the checkpoint, not that anyone but the operator did")
	}
	if pol.Operator != "" {
		notes = append(notes, "the validators are run by: "+pol.Operator)
	}
	if reg.Equivocating {
		return reg, notes, errors.New("the notary has recorded equivocation by this log: the key of the log signed two checkpoints of one size with different roots, and the notary froze the log")
	}
	if reg.Closed {
		notes = append(notes, fmt.Sprintf("the log is closed by an epoch change in the notary; the notary recorded the successor %s", reg.Successor))
		if w.asOf != nil || w.cosigned {
			notes = append(notes, "the successor was not checked: this is an archive judged as of a past time (--as-of), not a check of the current state")
			return reg, notes, nil
		}
		// A closed log is the past of the log; a check of the current state is only about the successor.
		if w.successorPath == "" {
			return reg, notes, fmt.Errorf("the notary closed this log in an epoch change and recorded %s as its successor: a check of the current state must verify the successor, so give its notary proof with --successor-proof FILE (or judge an archive with --as-of)", reg.Successor)
		}
		raw, err := readArg(w.successorPath, notaryproof.MaxProofSize)
		if err != nil {
			return reg, notes, fmt.Errorf("--successor-proof: %w", err)
		}
		sp, err := notaryproof.Parse(raw)
		if err != nil {
			return reg, notes, fmt.Errorf("--successor-proof: %w", err)
		}
		sreg, err := notaryproof.Verify(sp, pol.Pin(), opt)
		if err != nil {
			return reg, notes, fmt.Errorf("the proof of the successor %s: %w", reg.Successor, err)
		}
		switch {
		case sreg.Origin != reg.Successor:
			return reg, notes, fmt.Errorf("the successor proof is for %s, the notary recorded the successor %s", sreg.Origin, reg.Successor)
		case sreg.Equivocating:
			return reg, notes, fmt.Errorf("the successor %s has recorded equivocation", sreg.Origin)
		case sreg.Epoch <= reg.Epoch:
			return reg, notes, fmt.Errorf("the successor %s is at epoch %d, not after epoch %d of the closed log", sreg.Origin, sreg.Epoch, reg.Epoch)
		case sreg.Closed:
			return reg, notes, fmt.Errorf("the successor %s is closed too (successor %s): give the proof of the log that is current", sreg.Origin, sreg.Successor)
		}
		notes = append(notes, fmt.Sprintf("the successor %s (epoch %d, size %d) was verified against the same pin: the state of the log now is the state of the successor", sreg.Origin, sreg.Epoch, sreg.Size))
	}
	return reg, notes, nil
}

// runNotary is the command "notary".
func (e *env) runNotary(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(e.stdout, "Usage: kingres-verify notary check PROOF_FILE --trust FILE [--note NOTE_FILE --log aggregate:<id>] [--origin ORIGIN] [--as-of TIME|cosigned] [--now TIME] [--json]\n\n"+
			"  check   verify a notary proof against the notary_policy of the trust file: the validator set must be the pinned one\n"+
			"          (a proof of another set is refused and you are told to refresh the pinned set from another channel), the pin must be\n"+
			"          younger than its trust period, validators holding more than two thirds of the voting power must have signed the\n"+
			"          block, the registry entry must lead to the application hash of the block, and the block must be younger than\n"+
			"          max_notary_age. With --note and --log the checkpoint in NOTE_FILE is verified like the checkpoint command does and\n"+
			"          must be the head the proof registers; without them the registration the proof shows is printed.\n"+
			"          A trust file without a notary_policy fails here.\n\n"+
			"Exit status: 0 verified, 1 verification failed (step notary), 2 usage or input error.\n")
		if len(args) == 0 {
			return exit(ExitUsage)
		}
		return exit(ExitOK)
	}
	if args[0] != "check" {
		fmt.Fprintf(e.stderr, "kingres-verify notary: unknown subcommand %s, expected check\n", untrusted(fmt.Sprintf("%q", args[0])))
		return exit(ExitUsage)
	}
	rest := args[1:]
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
			fmt.Fprintln(e.stderr, "kingres-verify notary check: expected one proof file")
			return exit(ExitUsage)
		}
		file = a
	}
	if file == "" {
		fmt.Fprintln(e.stderr, "kingres-verify notary check: missing the proof file")
		return exit(ExitUsage)
	}
	// with a checkpoint the notary policy is judged by the same code as every other command
	for _, a := range out {
		if a == "--note" || a == "-note" || strings.HasPrefix(a, "--note=") || strings.HasPrefix(a, "-note=") {
			return e.runCheckpoint(append(out, "--notary-proof", file, "--require-notary"))
		}
	}
	return e.runNotaryStandalone(file, out)
}

func (e *env) runNotaryStandalone(file string, args []string) int {
	fs, asJSON := e.newFlagsWithExit("notary check", "PROOF_FILE --trust FILE [--origin ORIGIN] [--as-of TIME|cosigned] [--now TIME] [--json]",
		"Verify a notary proof against the notary_policy of the trust file and print the registration it shows.", "0 verified, 1 verification failed, 2 usage or input error.")
	trustPath := fs.String("trust", "", "trust file (JSON)")
	origin := fs.String("origin", "", "fail unless the proof is for this origin")
	asOf := fs.String("as-of", "", "judge the freshness as of this time (RFC 3339), or \"cosigned\" to not judge it")
	nowFlag := fs.String("now", "", "time for the freshness and the trust period, RFC 3339 (default: system clock)")
	successor := fs.String("successor-proof", "", "the notary proof of the successor log, required to check the current state of a log that the notary closed")
	if code, done := e.parseFlags(fs, args); done {
		return code
	}
	const cmd = "notary check"
	r := &result{cmd: cmd}
	if *trustPath == "" {
		return e.inputError(cmd, *asJSON, errors.New("missing --trust"))
	}
	td, err := readArg(*trustPath, trust.MaxFileSize)
	if err != nil {
		return e.inputError(cmd, *asJSON, err)
	}
	tf, err := trust.Parse(td)
	if err != nil {
		return e.inputError(cmd, *asJSON, fmt.Errorf("trust file %s: %w", *trustPath, err))
	}
	if tf.Notary == nil {
		return e.finishFailed(r, *asJSON, "notary", errors.New("the trust file has no notary_policy"))
	}
	var w witMode
	if *asOf != "" {
		w, err = witOpts{asOf: *asOf, asOfGiven: true}.parse()
		if err != nil {
			return e.inputError(cmd, *asJSON, err)
		}
	}
	w.successorPath = *successor
	now, _, err := parseNow(nowArg{val: *nowFlag, given: *nowFlag != ""})
	if err != nil {
		return e.inputError(cmd, *asJSON, err)
	}
	raw, err := readArg(file, notaryproof.MaxProofSize)
	if err != nil {
		return e.inputError(cmd, *asJSON, err)
	}
	p, err := notaryproof.Parse(raw)
	if err != nil {
		return e.finishFailed(r, *asJSON, "notary", err)
	}
	reg, notes, err := verifyNotaryProof(p, tf.Notary, w, now)
	r.notes = append(r.notes, notes...)
	if err != nil {
		return e.finishFailed(r, *asJSON, "notary", err)
	}
	if *origin != "" && reg.Origin != *origin {
		return e.finishFailed(r, *asJSON, "origin", fmt.Errorf("the proof is for %s, not for %s", reg.Origin, *origin))
	}
	r.ok("proof", fmt.Sprintf("the validator set is the pinned one and validators holding %d of %d voting power signed block %d", reg.SignedPower, reg.TotalPower, p.Header.Height))
	r.ok("registration", fmt.Sprintf("%s: size %d, root %s, registered at block %d", reg.Origin, reg.Size, reg.Root, reg.RegisteredHeight))
	r.headline = fmt.Sprintf("the notary registered %s at size %d.", reg.Origin, reg.Size)
	r.info = map[string]any{"origin": reg.Origin, "size": reg.Size, "root": reg.Root, "registered_height": reg.RegisteredHeight, "state_height": reg.StateHeight,
		"block_time": timeText(reg.HeaderTime), "signed_power": reg.SignedPower, "total_power": reg.TotalPower, "epoch": reg.Epoch}
	r.notProved = []string{
		"that the validators are independent of the operator of the log: that is your statement in the trust file, not something a proof can show",
		fmt.Sprintf("that this is the latest registration: a proof shows the state at one block, and this check accepts a block up to %s old (max_notary_age of your trust file, or not judged with --as-of): the log may have moved on or been closed since", tf.Notary.MaxAge),
		"that the data behind the checkpoint is right or authorised: the notary records checkpoints, it executes no SQL",
	}
	return e.finishOK(r, *asJSON)
}
