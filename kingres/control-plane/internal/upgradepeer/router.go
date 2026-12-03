// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradepeer

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
)

// Remote is what the leader asks of another server (Client).
type Remote interface {
	Receive(ctx context.Context, server string, f internalapi.UpgradeFrame, body io.Reader) (ReceiveResult, error)
	Verify(ctx context.Context, server string, r SetRequest) (HelperAnswer, error)
	Install(ctx context.Context, server string, r SetRequest) (HelperAnswer, error)
	Status(ctx context.Context, server string, ref *ReleaseRef, key string) (StatusResult, error)
	AddKey(ctx context.Context, server, key string, endorsement []byte) (HelperAnswer, error)
	RetireKey(ctx context.Context, server, fingerprint string, statement []byte) (HelperAnswer, error)
	Clean(ctx context.Context, server string, keep []ReleaseRef) (CleanResult, error)
}

var _ Remote = Client{}

// Router makes a call on this server's own agent when the server is the leader itself and over the internal API otherwise: the leader is a server of the cluster too, and the
// internal API does not call itself. The local call goes through the same Handle and the same checks as a call that arrives from the leader, so the two paths cannot differ.
type Router struct {
	Self   string
	Local  *Agent
	Remote Remote
}

var _ Remote = Router{}

// local says whether the call is for this server. The own server is called through its agent in the same process, with no check of the leader and no fence header: the caller is a step
// of the run on the leader, which the task engine fences, and the install is idempotent by request key (design, "Fencing of the upgrade calls"; review L2, decided 2026-12-01).
func (r Router) local(server string) bool { return server == r.Self && r.Local != nil }

// viaAgent runs a call of the agent as the HTTP layer would: the request is encoded as JSON, the answer decoded from JSON.
func viaAgent[T any](ctx context.Context, a *Agent, key string, body []byte) (T, error) {
	var out T
	res, err := a.Handle(ctx, key, body)
	if err != nil {
		return out, err
	}
	b, err := json.Marshal(res)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(b, &out)
}

func (r Router) Receive(ctx context.Context, server string, f internalapi.UpgradeFrame, body io.Reader) (ReceiveResult, error) {
	if !r.local(server) {
		return r.Remote.Receive(ctx, server, f, body)
	}
	res, err := r.Local.Receive(ctx, f, io.LimitReader(body, f.Size+1))
	if err != nil {
		return ReceiveResult{}, err
	}
	return res.(ReceiveResult), nil
}

func (r Router) Verify(ctx context.Context, server string, s SetRequest) (HelperAnswer, error) {
	if !r.local(server) {
		return r.Remote.Verify(ctx, server, s)
	}
	b, _ := json.Marshal(s)
	return viaAgent[HelperAnswer](ctx, r.Local, CallVerify, b)
}

func (r Router) Install(ctx context.Context, server string, s SetRequest) (HelperAnswer, error) {
	if !r.local(server) {
		return r.Remote.Install(ctx, server, s)
	}
	b, _ := json.Marshal(s)
	return viaAgent[HelperAnswer](ctx, r.Local, CallInstall, b)
}

func (r Router) Status(ctx context.Context, server string, ref *ReleaseRef, key string) (StatusResult, error) {
	if !r.local(server) {
		return r.Remote.Status(ctx, server, ref, key)
	}
	q := url.Values{}
	if key != "" {
		q.Set("key", key)
	}
	if ref != nil {
		q.Set("version", ref.Version)
		q.Set("major", fmt.Sprint(ref.Major))
	}
	return viaAgent[StatusResult](ctx, r.Local, CallStatus, []byte(q.Encode()))
}

func (r Router) Clean(ctx context.Context, server string, keep []ReleaseRef) (CleanResult, error) {
	if !r.local(server) {
		return r.Remote.Clean(ctx, server, keep)
	}
	b, _ := json.Marshal(CleanRequest{Keep: keep})
	return viaAgent[CleanResult](ctx, r.Local, CallClean, b)
}

func (r Router) AddKey(ctx context.Context, server, key string, endorsement []byte) (HelperAnswer, error) {
	if !r.local(server) {
		return r.Remote.AddKey(ctx, server, key, endorsement)
	}
	b, _ := json.Marshal(KeysRequest{Op: "add", Key: key, Endorsement: endorsement})
	return viaAgent[HelperAnswer](ctx, r.Local, CallKeys, b)
}

func (r Router) RetireKey(ctx context.Context, server, fingerprint string, statement []byte) (HelperAnswer, error) {
	if !r.local(server) {
		return r.Remote.RetireKey(ctx, server, fingerprint, statement)
	}
	b, _ := json.Marshal(KeysRequest{Op: "retire", Fingerprint: fingerprint, Statement: statement})
	return viaAgent[HelperAnswer](ctx, r.Local, CallKeys, b)
}

// Inventory is the installed packages as the helper reports them in one line ("kingres 0.2.0-1 pg18; kingres-jit 0.2.0-1 pg18"): the version of the main package and the optional
// parts that are installed ("plpython", "plperl", "jit", "dev"). ok is false for a text that does not start with a main package.
func Inventory(text string) (version string, parts []string, ok bool) {
	items := splitItems(text)
	if len(items) == 0 {
		return "", nil, false
	}
	for i, it := range items {
		name, ver, found := fieldsOf(it)
		if !found {
			return "", nil, false
		}
		if i == 0 {
			if name != "kingres" && !isRPMMain(name) {
				return "", nil, false
			}
			version = ver
			continue
		}
		parts = append(parts, partOf(name))
	}
	return version, parts, true
}
