// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import "fmt"

// keepTLSRequired completes the body of "network set" with the setting of TLS that the cluster has now when neither --tls-required nor --data names it: the request replaces the
// whole rule set, and a request that leaves out tlsRequired means "TLS is not required", so a command that only changes the rules would otherwise turn a requirement off.
func keepTLSRequired(c *Ctx, _ []string, req *Request) error {
	body, _ := req.Body.(map[string]any)
	if body == nil {
		body = map[string]any{}
	}
	if _, given := body["tlsRequired"]; given {
		return nil
	}
	resp, err := c.Call("getNetworkAccess", Request{})
	if err != nil {
		return fmt.Errorf("reading the current network access to keep its TLS setting (give --tls-required=true or --tls-required=false to set it yourself): %w", c.problem(err))
	}
	var cur struct {
		TLSRequired *bool `json:"tlsRequired"`
	}
	if err := resp.JSON(&cur); err != nil || cur.TLSRequired == nil {
		return fmt.Errorf("the current network access does not say whether TLS is required: give --tls-required=true or --tls-required=false")
	}
	body["tlsRequired"] = *cur.TLSRequired
	req.Body = body
	return nil
}
