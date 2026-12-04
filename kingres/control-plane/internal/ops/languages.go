// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// Phase 16, section 4.4: the languages of the optional packages (PL/Python, PL/Perl) are entries of the extension registry that need their package, and an
// untrusted one gives the power of the service user of the server. Nothing here puts an entry into the registry: the registry is the owner's list, and the
// mechanics work for whatever entries it has. The install already runs as the service role (kingres.switch_extension_on through the service connection), so a
// kingres_admin who may switch an entry on gets what a superuser would; what the code adds is the request fields, the audit and the revoke of PUBLIC.

// languageReasonMax is the longest reason of the request.
const languageReasonMax = 500

// languageGate checks the confirmation and the reason of the request of an install of an entry that needs them (an untrusted language, and a trusted one whose
// USAGE goes to PUBLIC at creation). The confirmation is the identifier of the confirmation text, so that a script confirms the same words as the console;
// the reason goes into the audit record.
func languageGate(e extregistry.Entry, ack, reason string) error {
	want := e.NeedsLanguageConfirmation()
	if want == "" {
		return nil
	}
	var fields []problem.FieldError
	if ack != want {
		fields = append(fields, field("/acknowledgeUntrustedLanguage", fmt.Sprintf("must be %q: confirm the text of %s", want, e.Name), "required"))
	}
	r := strings.TrimSpace(reason)
	switch n := utf8.RuneCountInString(r); {
	case n == 0:
		fields = append(fields, field("/reason", "is required: say why the language is switched on (it goes into the audit record)", "required"))
	case n > languageReasonMax:
		fields = append(fields, field("/reason", fmt.Sprintf("must be at most %d characters", languageReasonMax), "out_of_range"))
	}
	if len(fields) > 0 {
		return problem.Validation("The request is invalid.", fields...)
	}
	return nil
}

// inPackage is the text that names the optional package of an entry, for a refusal.
func inPackage(e extregistry.Entry) string {
	if e.Package == "" {
		return ""
	}
	return " (it is in the optional package " + e.Package + ")"
}

// auditAs writes an audit event for the role that made the request (nil hook: none).
func (o *Ops) auditAs(ctx context.Context, actor, action string, details map[string]any) {
	if o.ActorAudit != nil {
		o.ActorAudit(ctx, actor, action, details)
	}
}

// revokePublicUsage revokes USAGE of the language from PUBLIC in the database on this server (idempotent). PostgreSQL grants USAGE on a trusted language to
// PUBLIC when it is created, so every role that may create functions could otherwise run code of the language in the server.
func (o *Ops) revokePublicUsage(ctx context.Context, db, lang string) error {
	if o.revokeOverride != nil {
		return o.revokeOverride(ctx, db, lang)
	}
	if o.Service == nil {
		return extErr(problem.ServerRequirementMissing, "this server has no managed instance (SQLSTATE KE004)")
	}
	id, err := sqlx.NewIdent(lang)
	if err != nil {
		return err
	}
	c, err := o.Service.ServiceConn(ctx, db)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	return keProblem(run(ctx, c, stmt().Text("REVOKE USAGE ON LANGUAGE").ID(id).Text("FROM PUBLIC")))
}

// knownUntrustedLanguages are the names of the untrusted procedural languages of PostgreSQL and the aliases that older releases used. An entry of the registry
// that is one of them carries UntrustedLanguage and goes through languageGate; the escape hatch (ExtAllowUnlisted) must not be a way around that gate
// (security review of increment 11, L2).
var knownUntrustedLanguages = map[string]bool{
	"plpythonu": true, "plpython2u": true, "plpython3u": true, "plperlu": true, "pltclu": true, "pljavau": true, "plrubyu": true, "plshu": true,
}

// refuseUnlistedUntrustedLanguage refuses an install of a name that the registry does not list when the name is a known untrusted language: those are switched
// on only as entries of the registry, with the confirmation and the reason of languageGate.
func refuseUnlistedUntrustedLanguage(name string, listed bool) error {
	if listed || !knownUntrustedLanguages[strings.ToLower(name)] {
		return nil
	}
	return problem.Validation("The request is invalid.", field("/name", fmt.Sprintf("%s is an untrusted language and is not in the extension registry: it cannot be switched on through the unlisted-extension setting", name), "invalid"))
}
