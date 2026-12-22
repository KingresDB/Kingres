// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
)

// templateRegexp turns a path template into a regular expression.
func templateRegexp(o contract.Operation) *regexp.Regexp {
	re := regexp.QuoteMeta(contract.BasePath + o.Path)
	re = regexp.MustCompile(`\\\{[A-Za-z]+\\\}`).ReplaceAllString(re, `[^/?]+`)
	return regexp.MustCompile("^" + re + `(\?.*)?$`)
}

func dummyArgs(s Spec) []string {
	var args []string
	for _, a := range s.Args {
		switch a.Kind {
		case ArgDatabase:
			args = append(args, "db1")
		case ArgSchema:
			args = append(args, "db1/sch")
		case ArgTable:
			args = append(args, "db1/sch.tbl")
		default:
			args = append(args, "v1")
		}
	}
	return args
}

func requiredFlags(s Spec) []string {
	var out []string
	for _, f := range s.Flags {
		if !f.Required {
			continue
		}
		v := "x"
		switch f.Kind {
		case "int", "float", "intlist":
			v = "1"
		case "list":
			v = "a,b"
		case "bool":
			v = "true"
		case "duration":
			v = "2h"
		case "file":
			v = "-"
		case "json":
			v = `{"a":1}`
		case "gobackmethod":
			v = "swap"
		}
		out = append(out, "--"+f.Name+"="+v)
	}
	return out
}

// TestEverySpecCallsItsOperation runs every data command against the fake and
// checks that it made the request of its operation: the method, the path of the
// template, the bearer token, and a body only where the operation has one.
func TestEverySpecCallsItsOperation(t *testing.T) {
	ops := map[string]contract.Operation{}
	for _, o := range contract.Operations() {
		ops[o.ID] = o
	}
	for _, s := range specs {
		t.Run(s.Name, func(t *testing.T) {
			// "network set" reads the setting that it keeps before it replaces the rules
			f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
				if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/settings/network-access") {
					writeJSONBody(w, 200, `{"revision":1,"tlsRequired":false,"rules":[]}`)
					return
				}
				writeJSONBody(w, 200, `{}`)
			})
			e := newEnv(t, f)
			e.vars["KINGRES_SETUP_TOKEN"] = "setup-secret"
			e.vars["KINGRES_BACKUP_KEY"] = "sheet-secret"
			e.vars["KINGRES_LDAP_BIND_PASSWORD"] = "bind-secret-value"
			words := strings.Fields(s.Name)
			args := append(append(append([]string{}, words...), dummyArgs(s)...), requiredFlags(s)...)
			if s.NeedBody {
				args = append(args, `--data={"a":1}`)
			}
			args = append(args, "--yes")
			code, out, errs := e.run(args...)
			if code != ExitOK {
				t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, out, errs)
			}
			r := f.last()
			op := ops[s.Op]
			if r.Method != op.Method {
				t.Errorf("method %s, want %s", r.Method, op.Method)
			}
			if !templateRegexp(op).MatchString(r.Path) {
				t.Errorf("path %s does not match %s", r.Path, op.Path)
			}
			if !op.Public() && r.Header.Get("Authorization") != "Bearer tok-123" {
				t.Errorf("authorization %q", r.Header.Get("Authorization"))
			}
			if strings.Contains(out+errs, "tok-123") || strings.Contains(out+errs, "setup-secret") || strings.Contains(out+errs, "bind-secret-value") || strings.Contains(out+errs, "sheet-secret") {
				t.Errorf("a secret is in the output:\n%s\n%s", out, errs)
			}
		})
	}
}

func TestBodiesAndQueries(t *testing.T) {
	type tc struct {
		name  string
		args  []string
		path  string // expected request path and query
		body  string // expected JSON body, "" for none
		stdin string
	}
	cases := []tc{
		{"recovery observe", []string{"recovery", "observe", "--subject", "restore", "--id", "3", "--kind", "dataCheck", "--observed-at", "2026-12-22T10:00:00Z", "--name", "reconcile", "--result", "pass"},
			"/api/v1/recovery/observations", `{"kind":"dataCheck","name":"reconcile","observedAt":"2026-12-22T10:00:00Z","result":"pass","subjectId":"3","subjectType":"restore"}`, ""},
		{"redundancy episodes", []string{"replication", "redundancy", "--group", "2", "--open", "true"}, "/api/v1/replication/redundancy-episodes?group=2&open=true", "", ""},
		{"database create", []string{"database", "create", "sales", "--sharded", "--buckets", "256", "--durability", "syncApply", "--ledger-mode", "appendOnly", "--owner", "app"},
			"/api/v1/databases", `{"name":"sales","sharding":{"enabled":true,"bucketCount":256},"replication":{"durability":"syncApply"},"ledger":{"mode":"appendOnly"},"general":{"owner":"app"}}`, ""},
		{"database create locale", []string{"database", "create", "words", "--lc-collate", "en_US.UTF-8", "--lc-ctype", "en_US.UTF-8"},
			"/api/v1/databases", `{"name":"words","general":{"lcCollate":"en_US.UTF-8","lcCtype":"en_US.UTF-8"}}`, ""},
		{"database create-options", []string{"database", "create-options"}, "/api/v1/database-create-options", "", ""},
		{"atomic-visibility set", []string{"atomic-visibility", "set", "sales", "--mode", "enforce", "--scope", "statements"}, "/api/v1/databases/sales/atomic-visibility", `{"mode":"enforce","scope":"statements"}`, ""},
		{"atomic-visibility status", []string{"atomic-visibility", "status", "sales"}, "/api/v1/databases/sales/atomic-visibility", "", ""},
		{"atomic-visibility kill", []string{"atomic-visibility", "kill"}, "/api/v1/atomic-visibility/kill", "", ""},
		{"atomic-visibility unkill", []string{"atomic-visibility", "unkill"}, "/api/v1/atomic-visibility/kill", "", ""},
		{"database drop", []string{"database", "drop", "sales", "--yes"}, "/api/v1/databases/sales?confirm=sales", "", ""},
		{"database unmanaged", []string{"database", "unmanaged"}, "/api/v1/unmanaged-databases", "", ""},
		{"database adopt", []string{"database", "adopt", "kexp", "--confirm", "kexp"}, "/api/v1/databases/kexp/adopt", `{"confirm":"kexp"}`, ""},
		{"database adopt full", []string{"database", "adopt", "kexp", "--confirm", "kexp", "--owner", "app", "--ledger-mode", "optIn", "--ledger-digest-seconds", "600", "--durability", "sync", "--ack", "search_path_objects,owner_superuser"},
			"/api/v1/databases/kexp/adopt", `{"confirm":"kexp","general":{"owner":"app"},"ledger":{"mode":"optIn","digestIntervalSeconds":600},"replication":{"durability":"sync"},"acknowledge":["search_path_objects","owner_superuser"]}`, ""},
		{"database adopt needs the typed name", []string{"database", "adopt", "kexp"}, "", "", ""},
		{"table distribute", []string{"table", "distribute", "sales/public.orders", "--column", "customer_id", "--buckets", "64", "--mode", "online"},
			"/api/v1/databases/sales/schemas/public/tables/orders/distribution", `{"method":"hash","distributionColumn":"customer_id","bucketCount":64,"mode":"online"}`, ""},
		{"table reference", []string{"table", "reference", "sales/public.countries"},
			"/api/v1/databases/sales/schemas/public/tables/countries/distribution", `{"method":"reference"}`, ""},
		{"table distribute delete snapshots", []string{"table", "distribute", "sales/public.orders", "--column", "id", "--delete-snapshots"},
			"/api/v1/databases/sales/schemas/public/tables/orders/distribution", `{"method":"hash","distributionColumn":"id","deleteSnapshots":true}`, ""},
		{"table alter delete snapshots", []string{"table", "alter", "sales/public.orders", "--buckets", "128", "--delete-snapshots"},
			"/api/v1/databases/sales/schemas/public/tables/orders/distribution", `{"bucketCount":128,"deleteSnapshots":true}`, ""},
		{"table undistribute delete snapshots", []string{"table", "undistribute", "sales/public.orders", "--yes", "--delete-snapshots", "true"},
			"/api/v1/databases/sales/schemas/public/tables/orders/distribution?deleteSnapshots=true", "", ""},
		{"rebalance plan options", []string{"rebalance", "plan", "--drain-only", "--move-limit", "5", "--exclude-servers", "s1,s2", "--max-concurrent-moves", "2"}, "/api/v1/rebalance/plan", `{"drainOnly":true,"moveLimit":5,"excludeServerIds":["s1","s2"],"maxConcurrentMoves":2}`, ""},
		{"schema distribute replica identity", []string{"schema", "distribute", "sales/audit", "--set-replica-identity-full"}, "/api/v1/databases/sales/schemas/audit/distribution", `{"setReplicaIdentityFull":true}`, ""},
		{"server failover targets", []string{"server", "failover", "s1", "--mode", "graceful", "--targets", `[{"shardGroupId":1,"serverId":"s2"}]`, "--yes"}, "/api/v1/servers/s1/failover", `{"mode":"graceful","targets":[{"shardGroupId":1,"serverId":"s2"}]}`, ""},
		{"bucket split parts", []string{"bucket", "split", "sales", "3", "5", "--parts", "4", "--verify", "none"}, "/api/v1/databases/sales/colocation-groups/3/buckets/5/split", `{"parts":4,"verify":"none"}`, ""},
		{"bucket split-preview parts", []string{"bucket", "split-preview", "sales", "3", "5", "--parts", "8"}, "/api/v1/databases/sales/colocation-groups/3/buckets/5/split-preview", `{"parts":8}`, ""},
		{"table distribute related", []string{"table", "distribute", "sales/public.orders", "--column", "id", "--related-tables", `[{"schema":"public","table":"items","distributionColumn":"order_id"}]`},
			"/api/v1/databases/sales/schemas/public/tables/orders/distribution", `{"method":"hash","distributionColumn":"id","relatedTables":[{"schema":"public","table":"items","distributionColumn":"order_id"}]}`, ""},
		{"table undistribute target group", []string{"table", "undistribute", "sales/public.orders", "--yes", "--target-group-id", "2"},
			"/api/v1/databases/sales/schemas/public/tables/orders/distribution?targetGroupId=2", "", ""},
		{"config params filters", []string{"config", "params", "--differing", "true", "--kind", "settable", "--state", "pendingRestart"}, "/api/v1/config/parameters?differing=true&kind=settable&state=pendingRestart", "", ""},
		{"config changes scope", []string{"config", "changes", "--scope-id", "kc3-n1"}, "/api/v1/config/changes?scopeId=kc3-n1", "", ""},
		{"schema list state", []string{"schema", "list", "sales", "--state", "moving"}, "/api/v1/databases/sales/schemas?state=moving", "", ""},
		{"table partitions paged", []string{"table", "partitions", "sales/public.orders", "--limit", "5", "--cursor", "c1"}, "/api/v1/databases/sales/schemas/public/tables/orders/partitions?cursor=c1&limit=5", "", ""},
		{"network set dry run", []string{"network", "set", "--dry-run", "true", "--revision", "3", "--tls-required=false", "--rules", "[]"}, "/api/v1/settings/network-access?dryRun=true", `{"revision":3,"rules":[],"tlsRequired":false}`, ""},
		{"table undistribute", []string{"table", "undistribute", "sales/public.orders", "--yes", "--mode", "blocking"},
			"/api/v1/databases/sales/schemas/public/tables/orders/distribution?mode=blocking", "", ""},
		{"schema move", []string{"schema", "move", "sales/audit", "--to-group", "3"}, "/api/v1/databases/sales/schemas/audit/moves", `{"targetShardGroupId":3}`, ""},
		{"server drain", []string{"server", "drain", "10.0.0.2", "--remove-when-done", "--max-concurrent-moves", "2", "--yes"}, "/api/v1/servers/10.0.0.2/drain", `{"removeWhenDone":true,"maxConcurrentMoves":2}`, ""},
		{"server failover switchover", []string{"server", "failover", "10.0.0.2", "--mode", "graceful", "--dry-run", "--groups", "1,2"}, "/api/v1/servers/10.0.0.2/failover", `{"mode":"graceful","dryRun":true,"shardGroupIds":[1,2]}`, ""},
		{"server add", []string{"server", "add", "10.0.0.9:8091", "--fingerprint", "ab:cd", "--setup-token-file", "-"}, "/api/v1/servers", `{"address":"10.0.0.9:8091","expectedFingerprint":"ab:cd","setupToken":"tok-new"}`, "tok-new\n"},
		{"server update", []string{"server", "update", "s1", "--weight", "1.5", "--should-have-shards=false"}, "/api/v1/servers/s1", `{"weight":1.5,"shouldHaveShards":false}`, ""},
		{"server id with colons is escaped", []string{"server", "show", "fe80::1"}, "/api/v1/servers/fe80::1", "", ""},
		{"rebalance start", []string{"rebalance", "start", "--strategy", "byDiskSize", "--database", "a,b", "--force"}, "/api/v1/rebalance", `{"strategy":"byDiskSize","databases":["a","b"],"force":true}`, ""},
		{"failover abandon", []string{"failover", "abandon", "--reason", "disk lost", "--yes"}, "/api/v1/failover/map/abandon", `{"reason":"disk lost"}`, ""},
		{"task list", []string{"task", "list", "--state", "failed", "--limit", "5"}, "/api/v1/tasks?limit=5&state=failed", "", ""},
		{"alert ack", []string{"alert", "ack", "17"}, "/api/v1/alerts/17/acknowledgement", "", ""},
		{"audit list", []string{"audit", "list", "--actor", "root_admin", "--action", "createDatabase"}, "/api/v1/audit?action=createDatabase&actor=root_admin", "", ""},
		{"config preview", []string{"config", "preview", "--set", "cluster:max_connections=200", "--set", "server@10.0.0.2:work_mem=64MB", "--expected-revision", "7"},
			"/api/v1/config/changes/preview", `{"changes":[{"level":"cluster","name":"max_connections","value":"200"},{"level":"server","name":"work_mem","scopeId":"10.0.0.2","value":"64MB"}],"expectedRevision":7}`, ""},
		{"config apply ipv6 scope", []string{"config", "apply", "--set", "server@fe80::2:work_mem=1MB"},
			"/api/v1/config/changes", `{"changes":[{"level":"server","name":"work_mem","scopeId":"fe80::2","value":"1MB"}]}`, ""},
		{"config apply removes a setting with an empty value", []string{"config", "apply", "--set", "cluster:synchronous_commit=", "--set", "database@sales:statement_timeout="},
			"/api/v1/config/changes", `{"changes":[{"level":"cluster","name":"synchronous_commit","value":null},{"level":"database","name":"statement_timeout","scopeId":"sales","value":null}]}`, ""},
		{"config revert", []string{"config", "revert", "12"}, "/api/v1/config/changes/12/revert", "", ""},
		{"ledger verify", []string{"ledger", "verify", "sales", "--scope", "full"}, "/api/v1/databases/sales/ledger/verifications", `{"scope":"full"}`, ""},
		{"ledger verify with checks", []string{"ledger", "verify", "sales", "--checks", "chain,anchors"}, "/api/v1/databases/sales/ledger/verifications", `{"checks":["chain","anchors"]}`, ""},
		{"ledger verify against a digest", []string{"ledger", "verify", "sales", "--scope", "full", "--checks", "chain", "--digest-id", "1"}, "/api/v1/databases/sales/ledger/verifications", `{"scope":"full","digestId":1,"checks":["chain"]}`, ""},
		{"ledger audit-ack", []string{"ledger", "audit-ack", "sales", "--reason", "restored", "--yes"}, "/api/v1/databases/sales/ledger/publication/audit/acknowledge", `{"reason":"restored"}`, ""},
		{"ledger audit-ack one group", []string{"ledger", "audit-ack", "sales", "--reason", "restored", "--shard-group", "1", "--yes"}, "/api/v1/databases/sales/ledger/publication/audit/acknowledge", `{"reason":"restored","shardGroupId":1}`, ""},
		{"ledger audit-ack needs a reason", []string{"ledger", "audit-ack", "sales", "--yes"}, "", "", ""},
		{"clone-snapshot settings set", []string{"settings", "clone-snapshot", "set", "--clone", "--clone-quiet-seconds", "90", "--table-snapshots=false"}, "/api/v1/settings/clone-snapshot", `{"clone":{"enabled":true,"quietSeconds":90},"tableSnapshots":{"enabled":false}}`, ""},
		{"database clone plan", []string{"database", "clone", "plan", "sales", "--mode", "structure", "--strategy", "walLog"}, "/api/v1/databases/sales/clone-plan?mode=structure&strategy=walLog", "", ""},
		{"database reopen", []string{"database", "reopen", "sales"}, "/api/v1/databases/sales/reopen", "", ""},
		{"database clone plan for snapshot", []string{"database", "clone", "plan", "sales", "--for", "snapshot"}, "/api/v1/databases/sales/clone-plan?for=snapshot", "", ""},
		{"database snapshot list", []string{"database", "snapshot", "list", "sales"}, "/api/v1/databases/sales/snapshots", "", ""},
		{"database snapshot orphans", []string{"database", "snapshot", "orphans"}, "/api/v1/orphan-snapshots", "", ""},
		{"database snapshot show", []string{"database", "snapshot", "show", "sales", "7"}, "/api/v1/databases/sales/snapshots/7", "", ""},
		{"database snapshot create", []string{"database", "snapshot", "create", "sales", "--label", "before-release", "--expires-in-days", "30", "--acknowledge-closure", "--expected-closed-seconds", "40"}, "/api/v1/databases/sales/snapshots", `{"acknowledgeClosure":true,"expectedClosedSecondsMax":40,"expireAfterDays":30,"label":"before-release"}`, ""},
		{"database snapshot update", []string{"database", "snapshot", "update", "sales", "7", "--label", "x", "--expires-at", "2027-03-01T00:00:00Z"}, "/api/v1/databases/sales/snapshots/7", `{"expiresAt":"2027-03-01T00:00:00Z","label":"x"}`, ""},
		{"database snapshot update clears the expiry", []string{"database", "snapshot", "update", "sales", "7", "--expires-at", "none"}, "/api/v1/databases/sales/snapshots/7", `{"expiresAt":null}`, ""},
		{"database snapshot delete", []string{"database", "snapshot", "delete", "sales", "7", "--yes"}, "/api/v1/databases/sales/snapshots/7?confirm=7", "", ""},
		{"table snapshot list", []string{"table", "snapshot", "list", "shop/public.orders"}, "/api/v1/databases/shop/schemas/public/tables/orders/snapshots", "", ""},
		{"table snapshot plan", []string{"table", "snapshot", "plan", "shop/public.orders"}, "/api/v1/databases/shop/schemas/public/tables/orders/snapshots/plan", "", ""},
		{"table snapshot create", []string{"table", "snapshot", "create", "shop/public.orders", "--label", "x", "--expires-in-days", "30"}, "/api/v1/databases/shop/schemas/public/tables/orders/snapshots", `{"label":"x","expireAfterDays":30}`, ""},
		{"table snapshot update", []string{"table", "snapshot", "update", "shop/public.orders", "7", "--expires-at", "none"}, "/api/v1/databases/shop/schemas/public/tables/orders/snapshots/7", `{"expiresAt":null}`, ""},
		{"table snapshot delete", []string{"table", "snapshot", "delete", "shop/public.orders", "7", "--yes"}, "/api/v1/databases/shop/schemas/public/tables/orders/snapshots/7?confirm=7", "", ""},
		{"table snapshot go-back plan", []string{"table", "snapshot", "go-back", "plan", "shop/public.orders", "7"}, "/api/v1/databases/shop/schemas/public/tables/orders/snapshots/7/go-back-plan", "", ""},
		{"table snapshot go-back plan without the kept state", []string{"table", "snapshot", "go-back", "plan", "shop/public.orders", "7", "--no-keep-before"}, "/api/v1/databases/shop/schemas/public/tables/orders/snapshots/7/go-back-plan?keepBefore=false", "", ""},
		{"table snapshot go-back", []string{"table", "snapshot", "go-back", "shop/public.orders", "7", "--yes"}, "/api/v1/databases/shop/schemas/public/tables/orders/snapshots/7/go-back", `{"confirm":"public.orders"}`, ""},
		{"table snapshot go-back without the kept state", []string{"table", "snapshot", "go-back", "shop/public.orders", "7", "--no-keep-before", "--ack", "tableReplaced", "--yes"}, "/api/v1/databases/shop/schemas/public/tables/orders/snapshots/7/go-back", `{"acknowledge":["tableReplaced"],"confirm":"public.orders","keepBefore":false}`, ""},
		{"database snapshot clone", []string{"database", "snapshot", "clone", "sales", "7", "sales_then", "--mode", "structure", "--copy-grants=false"}, "/api/v1/databases/sales/snapshots/7/clone", `{"name":"sales_then","mode":"structure","copyGrants":false}`, ""},
		{"database snapshot go-back plan", []string{"database", "snapshot", "go-back", "plan", "sales", "7"}, "/api/v1/databases/sales/snapshots/7/go-back-plan", "", ""},
		{"database snapshot go-back swap", []string{"database", "snapshot", "go-back", "sales", "7", "--method", "swap", "--yes"}, "/api/v1/databases/sales/snapshots/7/go-back", `{"confirm":"sales","method":"swap"}`, ""},
		{"database snapshot go-back copy-open", []string{"database", "snapshot", "go-back", "sales", "7", "--method", "copy-open", "--ack", "logicalSlotsLeft", "--yes"}, "/api/v1/databases/sales/snapshots/7/go-back", `{"acknowledge":["logicalSlotsLeft"],"confirm":"sales","method":"copyOpen"}`, ""},
		{"database clone", []string{"database", "clone", "sales", "sales_test", "--acknowledge-closure", "--expected-closed-seconds", "40", "--copy-grants=false"}, "/api/v1/databases/sales/clone", `{"name":"sales_test","acknowledgeClosure":true,"expectedClosedSecondsMax":40,"copyGrants":false}`, ""},
		{"clone-snapshot settings show", []string{"settings", "clone-snapshot", "show"}, "/api/v1/settings/clone-snapshot", "", ""},
		{"ledger audit-set", []string{"ledger", "audit-set", "--enabled=false", "--interval-seconds", "600"}, "/api/v1/ledger/publication/audit", `{"enabled":false,"intervalSeconds":600}`, ""},
		{"ledger witness list", []string{"ledger", "witness", "list"}, "/api/v1/ledger/witnesses", "", ""},
		{"ledger witness add", []string{"ledger", "witness", "add", "w1", "--submission-url", "https://w1.example:8443/", "--vkey", "w1+0a0b0c0d+AAAA", "--operator", "Acme", "--independent", "--enabled"},
			"/api/v1/ledger/witnesses", `{"name":"w1","submissionUrl":"https://w1.example:8443/","vkey":"w1+0a0b0c0d+AAAA","operator":"Acme","independentOfLogOperator":true,"enabled":true}`, ""},
		{"ledger witness add key from stdin", []string{"ledger", "witness", "add", "w2", "--submission-url", "https://w2.example/", "--vkey", "@-"},
			"/api/v1/ledger/witnesses", `{"name":"w2","submissionUrl":"https://w2.example/","vkey":"w2+0a0b0c0d+BBBB"}`, "w2+0a0b0c0d+BBBB\n"},
		{"ledger witness add needs the key", []string{"ledger", "witness", "add", "w3", "--submission-url", "https://w3.example/"}, "", "", ""},
		{"ledger witness add needs the url", []string{"ledger", "witness", "add", "w3", "--vkey", "k"}, "", "", ""},
		{"ledger witness update", []string{"ledger", "witness", "update", "4", "--enabled=false", "--monitor-url", "", "--name", "w9"},
			"/api/v1/ledger/witnesses/4", `{"enabled":false,"monitorUrl":"","name":"w9"}`, ""},
		{"ledger witness remove", []string{"ledger", "witness", "remove", "4", "--yes"}, "/api/v1/ledger/witnesses/4", "", ""},
		{"ledger witness settings", []string{"ledger", "witness", "settings", "--threshold", "3", "--max-age-seconds", "7200", "--max-skew-seconds", "60", "--assumed-colluding", "1"},
			"/api/v1/ledger/witness-settings", `{"threshold":3,"maxCosignatureAgeSeconds":7200,"maxCosignatureSkewSeconds":60,"assumedColluding":1}`, ""},
		{"ledger trust-file", []string{"ledger", "trust-file"}, "/api/v1/ledger/signing/trust-file", "", ""},
		{"ledger trust-file with the witness policy", []string{"ledger", "trust-file", "--with-witness-policy"}, "/api/v1/ledger/signing/trust-file?witnessPolicy=true", "", ""},
		{"ledger notary status", []string{"ledger", "notary", "status"}, "/api/v1/ledger/notary", "", ""},
		{"ledger notary on", []string{"ledger", "notary", "on"}, "/api/v1/ledger/notary-settings", `{"enabled":true}`, ""},
		{"ledger notary off", []string{"ledger", "notary", "off"}, "/api/v1/ledger/notary-settings", `{"enabled":false}`, ""},
		{"ledger trust-file with the notary policy", []string{"ledger", "trust-file", "--with-notary-policy"}, "/api/v1/ledger/signing/trust-file?notaryPolicy=true", "", ""},
		{"ledger trust-file with both", []string{"ledger", "trust-file", "--with-witness-policy", "--with-notary-policy"}, "/api/v1/ledger/signing/trust-file?notaryPolicy=true&witnessPolicy=true", "", ""},
		{"ledger witness policy", []string{"ledger", "witness", "policy"}, "/api/v1/ledger/witness-policy", "", ""},
		{"ledger epoch show", []string{"ledger", "epoch", "show", "sales"}, "/api/v1/databases/sales/ledger/aggregate-epoch", "", ""},
		{"ledger epoch start", []string{"ledger", "epoch", "start", "sales", "--kind", "restore", "--reason", "restored", "--yes"},
			"/api/v1/databases/sales/ledger/aggregate-epoch", `{"kind":"restore","reason":"restored","confirm":"sales"}`, ""},
		{"ledger epoch start with the head", []string{"ledger", "epoch", "start", "sales", "--kind", "other", "--reason", "x", "--confirm-head", "5:" + strings.Repeat("ab", 32), "--yes"},
			"/api/v1/databases/sales/ledger/aggregate-epoch", `{"kind":"other","reason":"x","confirm":"sales","confirmHead":"5:` + strings.Repeat("ab", 32) + `"}`, ""},
		{"ledger epoch start needs the kind", []string{"ledger", "epoch", "start", "sales", "--reason", "x", "--yes"}, "", "", ""},
		{"ledger epoch start asks without a terminal", []string{"ledger", "epoch", "start", "sales", "--kind", "restore", "--reason", "x"}, "", "", ""},
		{"ledger epoch resend", []string{"ledger", "epoch", "resend", "sales"}, "/api/v1/databases/sales/ledger/aggregate-epoch/resend", "", ""},
		{"ledger epoch abandon", []string{"ledger", "epoch", "abandon", "sales", "--reason", "gave up", "--yes"},
			"/api/v1/databases/sales/ledger/aggregate-epoch/abandon", `{"reason":"gave up","confirm":"sales"}`, ""},
		{"ledger epoch abandon needs a reason", []string{"ledger", "epoch", "abandon", "sales", "--yes"}, "", "", ""},
		{"ledger check-reports", []string{"ledger", "check-reports", "sales", "--kind", "anchors", "--task", "41"}, "/api/v1/databases/sales/ledger/check-reports?kind=anchors&taskId=41", "", ""},
		{"role create no secret", []string{"role", "create", "app", "--cluster-roles", "kingres_readonly", "--no-such"}, "", "", ""},
		{"role set-cluster-roles", []string{"role", "set-cluster-roles", "app", "--roles", "kingres_ops,kingres_readonly"}, "/api/v1/roles/app/cluster-roles", `{"clusterRoles":["kingres_ops","kingres_readonly"]}`, ""},
		{"query", []string{"query", "--database", "sales", "SELECT 1", "--row-limit", "5"}, "/api/v1/query", `{"database":"sales","sql":"SELECT 1","rowLimit":5}`, ""},
		{"query from stdin", []string{"query", "--database", "sales", "--file", "-"}, "/api/v1/query", `{"database":"sales","sql":"SELECT 2"}`, "SELECT 2\n"},
		{"ledger proof", []string{"ledger", "proof", "sales", "--schema", "public", "--table", "t", "--key", "id=42", "--key", "code=\"007\"", "--key", "name=bob"},
			"/api/v1/databases/sales/ledger/inclusion-proofs", `{"schema":"public","table":"t","primaryKey":{"id":42,"code":"007","name":"bob"}}`, ""},
		{"backup status", []string{"backup", "status"}, "/api/v1/backup", "", ""},
		{"backup settings show", []string{"backup", "settings", "show"}, "/api/v1/backup/settings", "", ""},
		{"backup settings set", []string{"backup", "settings", "set", "--archive", `{"timeoutSeconds":600}`, "--barrier", `{"capSecondsPerMinute":20}`}, "/api/v1/backup/settings", `{"archive":{"timeoutSeconds":600},"barrier":{"capSecondsPerMinute":20}}`, ""},
		{"backup settings set refuses a flag that is no group", []string{"backup", "settings", "set", "--timeout", "5"}, "", "", ""},
		{"backup repository list", []string{"backup", "repository", "list"}, "/api/v1/backup/repositories", "", ""},
		{"backup repository show", []string{"backup", "repository", "show", "3"}, "/api/v1/backup/repositories/3", "", ""},
		{"backup repository create", []string{"backup", "repository", "create", "main", "--directory", "/var/lib/kingres/repositories/main", "--acknowledge-plain-directory"}, "/api/v1/backup/repositories", `{"name":"main","kind":"directory","directory":"/var/lib/kingres/repositories/main","acknowledgePlainDirectory":true}`, ""},
		{"backup repository create needs the directory", []string{"backup", "repository", "create", "main"}, "", "", ""},
		{"backup repository create encrypted", []string{"backup", "repository", "create", "main", "--directory", "/var/lib/kingres/repositories/main", "--encryption", "public-key", "--public-key", "kingres-public-key-v1:AAAAA"},
			"/api/v1/backup/repositories", `{"name":"main","kind":"directory","directory":"/var/lib/kingres/repositories/main","encryption":"public-key","publicKey":"kingres-public-key-v1:AAAAA"}`, ""},
		{"backup repository create-s3", []string{"backup", "repository", "create-s3", "offsite", "--endpoint", "https://s3.eu-west-1.amazonaws.com", "--region", "eu-west-1", "--bucket", "kingres-backups", "--prefix", "prod", "--path-style", "--encryption", "shared-key"},
			"/api/v1/backup/repositories", `{"name":"offsite","kind":"s3","s3":{"endpoint":"https://s3.eu-west-1.amazonaws.com","region":"eu-west-1","bucket":"kingres-backups","prefix":"prod","pathStyle":true},"encryption":"shared-key"}`, ""},
		{"backup repository create-s3 needs the bucket", []string{"backup", "repository", "create-s3", "offsite", "--endpoint", "https://s3.example", "--region", "r"}, "", "", ""},
		{"backup repository credentials from stdin", []string{"backup", "repository", "credentials", "3", "--data", "@-"}, "/api/v1/backup/repositories/3/credentials", `{"accessKeyId":"AKIAEXAMPLE","secretAccessKey":"example-secret","sessionToken":"example-token"}`,
			`{"accessKeyId":"AKIAEXAMPLE","secretAccessKey":"example-secret","sessionToken":"example-token"}`},
		{"backup repository check-key from stdin", []string{"backup", "repository", "check-key", "3", "--key-file", "-"}, "/api/v1/backup/repositories/3/check-key", `{"key":"kingres-shared-key-v1:AAAAA-BBBBB"}`, "kingres-shared-key-v1:AAAAA-BBBBB\n"},
		{"backup repository probe", []string{"backup", "repository", "probe", "3"}, "/api/v1/backup/repositories/3/probe", "", ""},
		{"backup archive status", []string{"backup", "archive", "status"}, "/api/v1/backup/archive", "", ""},
		{"backup lineage list", []string{"backup", "lineage", "list"}, "/api/v1/backup/lineages", "", ""},
		{"backup list", []string{"backup", "list", "--lineage", "2", "--kind", "full"}, "/api/v1/backup/backups?kind=full&lineageId=2", "", ""},
		{"backup show", []string{"backup", "show", "9"}, "/api/v1/backup/backups/9", "", ""},
		{"backup server-settings show", []string{"backup", "server-settings", "show", "s2"}, "/api/v1/backup/servers/s2/settings", "", ""},
		{"backup server-settings set", []string{"backup", "server-settings", "set", "s2", "--rate-limit", "20", "--push-parallelism", "null"}, "/api/v1/backup/servers/s2/settings", `{"pushParallelism":null,"rateLimitMegabytesPerSecond":20}`, ""},
		{"backup retention show", []string{"backup", "retention", "show", "3"}, "/api/v1/backup/repositories/3/retention", "", ""},
		{"backup retention set", []string{"backup", "retention", "set", "3", "--full-count", "4", "--full-days", "30", "--incremental-per-full", "6", "--archive-days", "0", "--keep-restore-points", "10"}, "/api/v1/backup/repositories/3/retention", `{"archiveDays":0,"fullCount":4,"fullDays":30,"incrementalPerFull":6,"keepRestorePoints":10}`, ""},
		{"backup retention set needs every number", []string{"backup", "retention", "set", "3", "--full-count", "4"}, "", "", ""},
		{"backup run", []string{"backup", "run", "--kind", "incremental", "--groups", "0,1", "--fallback-to-full"}, "/api/v1/backup/runs", `{"kind":"incremental","groups":[0,1],"fallbackToFull":true}`, ""},
		{"backup enable", []string{"backup", "enable", "--restore-points", "interval", "--every-minutes", "30", "--repository", "2", "--acknowledge-reload", "--wal-device", "[{\"serverId\":\"s1\",\"autoAbandonPercent\":80}]"}, "/api/v1/backup/enable", `{"acknowledgeReload":true,"repositoryId":2,"restorePointSchedule":{"everyMinutes":30,"mode":"interval"},"walDevicePolicy":[{"autoAbandonPercent":80,"serverId":"s1"}]}`, ""},
		{"backup enable needs the restore point choice", []string{"backup", "enable", "--acknowledge-reload"}, "", "", ""},
		{"backup enable needs the acknowledgement", []string{"backup", "enable", "--restore-points", "aroundBackupsOnly"}, "", "", ""},
		{"backup disable", []string{"backup", "disable", "--confirm", "disable", "--acknowledge-chain-break"}, "/api/v1/backup/disable", `{"acknowledgeChainBreak":true,"confirm":"disable"}`, ""},
		{"backup disable needs the word", []string{"backup", "disable", "--acknowledge-chain-break"}, "", "", ""},
		{"backup run needs the kind", []string{"backup", "run"}, "", "", ""},
		{"backup expire dry run", []string{"backup", "expire", "3", "--dry-run"}, "/api/v1/backup/repositories/3/expire?dryRun=true", "", ""},
		{"backup run list", []string{"backup", "run", "list"}, "/api/v1/backup/runs", "", ""},
		{"backup run show", []string{"backup", "run", "show", "5"}, "/api/v1/backup/runs/5", "", ""},
		{"backup restore-point list", []string{"backup", "restore-point", "list"}, "/api/v1/backup/restore-points", "", ""},
		{"backup restore-point show", []string{"backup", "restore-point", "show", "3"}, "/api/v1/backup/restore-points/3", "", ""},
		{"backup restore-point create", []string{"backup", "restore-point", "create", "--repository", "2"}, "/api/v1/backup/restore-points", `{"repositoryId":2}`, ""},
		{"backup restore-point create without a repository", []string{"backup", "restore-point", "create"}, "/api/v1/backup/restore-points", `{}`, ""},
		{"backup catalog rebuild", []string{"backup", "catalog", "rebuild"}, "/api/v1/backup/catalog/rebuild", `{}`, ""},
		{"backup verify", []string{"backup", "verify", "9", "--level", "restore"}, "/api/v1/backup/backups/9/verify", `{"level":"restore"}`, ""},
		{"backup verify needs the level", []string{"backup", "verify", "9"}, "", "", ""},
		{"backup restore plan", []string{"backup", "restore", "plan", "--kind", "table", "--target", "restorePoint", "--restore-point", "3", "--database", "shop", "--table", "public.orders", "--new-name", "orders_old"}, "/api/v1/backup/restores/plan", `{"database":"shop","kind":"table","newName":"orders_old","table":"public.orders","target":{"restorePointId":3,"type":"restorePoint"}}`, ""},
		{"backup restore plan to a time", []string{"backup", "restore", "plan", "--kind", "database", "--target", "time", "--time", "2026-12-01T10:30:00Z", "--database", "shop", "--new-name", "shop_old", "--group", "0"}, "/api/v1/backup/restores/plan", `{"database":"shop","groupId":0,"kind":"database","newName":"shop_old","target":{"time":"2026-12-01T10:30:00Z","type":"time"}}`, ""},
		{"backup restore plan needs the kind", []string{"backup", "restore", "plan", "--target", "latest"}, "", "", ""},
		{"backup restore table", []string{"backup", "restore", "table", "--target", "restorePoint", "--restore-point", "3", "--database", "shop", "--table", "orders", "--new-name", "orders_old", "--plan-digest", "abc"}, "/api/v1/backup/restores", `{"database":"shop","kind":"table","newName":"orders_old","planDigest":"abc","table":"orders","target":{"restorePointId":3,"type":"restorePoint"}}`, ""},
		{"backup restore table needs the plan digest", []string{"backup", "restore", "table", "--target", "latest", "--database", "shop", "--table", "orders", "--new-name", "o2"}, "", "", ""},
		{"backup restore database", []string{"backup", "restore", "database", "--target", "restorePoint", "--restore-point", "3", "--database", "shop", "--new-name", "shop_old", "--plan-digest", "abc"}, "/api/v1/backup/restores", `{"database":"shop","kind":"database","newName":"shop_old","planDigest":"abc","target":{"restorePointId":3,"type":"restorePoint"}}`, ""},
		{"backup restore instance", []string{"backup", "restore", "instance", "--group", "2", "--plan-digest", "abc", "--confirm-word", "restore", "--confirm-group", "2", "--last-archived-time", "2026-12-01T10:00:00Z", "--acknowledge-data-loss"}, "/api/v1/backup/restores", `{"acknowledgeDataLoss":true,"confirm":{"groupId":2,"lastArchivedTime":"2026-12-01T10:00:00Z","word":"restore"},"groupId":2,"kind":"instance","planDigest":"abc","target":{"type":"latest"}}`, ""},
		{"backup restore instance needs the typed word", []string{"backup", "restore", "instance", "--group", "2", "--plan-digest", "abc", "--confirm-group", "2", "--last-archived-time", "2026-12-01T10:00:00Z", "--acknowledge-data-loss"}, "", "", ""},
		{"backup restore instance needs the acknowledgement", []string{"backup", "restore", "instance", "--group", "2", "--plan-digest", "abc", "--confirm-word", "restore", "--confirm-group", "2", "--last-archived-time", "2026-12-01T10:00:00Z"}, "", "", ""},
		{"backup restore cluster", []string{"backup", "restore", "cluster", "--restore-point", "4", "--plan-digest", "abc", "--confirm-word", "restore", "--confirm-cluster", "prod", "--confirm-restore-point", "rp1", "--acknowledge-data-loss", "--acknowledge-downtime", "--acknowledge-ledger", "--acknowledge-sequences", "--acknowledge-standbys"}, "/api/v1/backup/restores", `{"acknowledgeDataLoss":true,"acknowledgeDowntime":true,"acknowledgeLedger":true,"acknowledgeSequences":true,"acknowledgeStandbys":true,"confirm":{"clusterName":"prod","restorePoint":"rp1","word":"restore"},"kind":"cluster","planDigest":"abc","target":{"restorePointId":4,"type":"restorePoint"}}`, ""},
		{"backup restore cluster needs every acknowledgement", []string{"backup", "restore", "cluster", "--restore-point", "4", "--plan-digest", "abc", "--confirm-word", "restore", "--confirm-cluster", "prod", "--confirm-restore-point", "rp1", "--acknowledge-data-loss"}, "", "", ""},
		{"backup restore resume", []string{"backup", "restore", "resume", "5"}, "/api/v1/backup/restores/5/resume", "", ""},
		{"backup restore rollback", []string{"backup", "restore", "rollback", "5", "--yes"}, "/api/v1/backup/restores/5/rollback", `{"confirm":"rollback"}`, ""},
		{"backup restore takeover", []string{"backup", "restore", "takeover", "5", "--yes"}, "/api/v1/backup/restores/5/takeover", `{"confirm":"takeover"}`, ""},
		{"backup restore cleanup", []string{"backup", "restore", "cleanup", "5", "--yes"}, "/api/v1/backup/restores/5/cleanup", `{"confirm":"cleanup"}`, ""},
		{"backup restore list", []string{"backup", "restore", "list"}, "/api/v1/backup/restores", "", ""},
		{"backup restore show", []string{"backup", "restore", "show", "5"}, "/api/v1/backup/restores/5", "", ""},
		{"backup schedule list", []string{"backup", "schedule", "list"}, "/api/v1/backup/schedules", "", ""},
		{"backup schedule show", []string{"backup", "schedule", "show", "4"}, "/api/v1/backup/schedules/4", "", ""},
		{"backup schedule create", []string{"backup", "schedule", "create", "nightly", "--kind", "incremental", "--cron", "0 2 * * *", "--timezone", "Europe/Berlin", "--fallback-to-full"}, "/api/v1/backup/schedules", `{"name":"nightly","kind":"incremental","cron":"0 2 * * *","timezone":"Europe/Berlin","options":{"fallbackToFull":true}}`, ""},
		{"backup schedule create needs the cron", []string{"backup", "schedule", "create", "nightly", "--kind", "full"}, "", "", ""},
		{"backup schedule update", []string{"backup", "schedule", "update", "4", "nightly", "--kind", "full", "--cron", "0 3 * * 0", "--enabled=false"}, "/api/v1/backup/schedules/4", `{"name":"nightly","kind":"full","cron":"0 3 * * 0","enabled":false}`, ""},
		{"backup schedule delete", []string{"backup", "schedule", "delete", "4", "--yes"}, "/api/v1/backup/schedules/4", "", ""},
		{"backup repository delete", []string{"backup", "repository", "delete", "4", "--yes"}, "/api/v1/backup/repositories/4", "", ""},
		{"extension show", []string{"extension", "show", "pg_trgm"}, "/api/v1/extensions/pg_trgm", "", ""},
		{"extension catalog", []string{"extension", "catalog"}, "/api/v1/extensions", "", ""},
		{"extension packages", []string{"extension", "packages"}, "/api/v1/extensions/packages", "", ""},
		{"database extension list", []string{"database", "extension", "list", "sales"}, "/api/v1/databases/sales/extensions", "", ""},
		{"database extension install", []string{"database", "extension", "install", "sales", "pg_trgm", "--version", "1.6", "--schema", "ext"}, "/api/v1/databases/sales/extensions", `{"name":"pg_trgm","version":"1.6","schema":"ext"}`, ""},
		{"database extension install defaults", []string{"database", "extension", "install", "sales", "hstore"}, "/api/v1/databases/sales/extensions", `{"name":"hstore"}`, ""},
		{"database extension update", []string{"database", "extension", "update", "sales", "pg_trgm", "--version", "1.7", "--yes"}, "/api/v1/databases/sales/extensions/pg_trgm", `{"version":"1.7"}`, ""},
		{"database extension update needs a version", []string{"database", "extension", "update", "sales", "pg_trgm", "--yes"}, "", "", ""},
		{"database extension remove", []string{"database", "extension", "remove", "sales", "pg_trgm", "--yes"}, "/api/v1/databases/sales/extensions/pg_trgm", "", ""},
		{"database extension remove dry run", []string{"database", "extension", "remove", "sales", "pg_trgm", "--dry-run", "--yes"}, "/api/v1/databases/sales/extensions/pg_trgm?dryRun=true", "", ""},
		{"database extension plan-switch", []string{"database", "extension", "plan-switch", "sales", "pg_trgm", "--state", "on", "--schema", "ext"}, "/api/v1/databases/sales/extensions/pg_trgm/switch-plan", `{"state":"on","schema":"ext"}`, ""},
		{"database extension-catalogue", []string{"database", "extension-catalogue", "sales"}, "/api/v1/databases/sales/extensions/catalogue", "", ""},
		{"database feature-set", []string{"database", "feature-set", "sales"}, "/api/v1/databases/sales/features", "", ""},
		{"upgrade status", []string{"upgrade", "status"}, "/api/v1/upgrade", "", ""},
		{"upgrade check", []string{"upgrade", "check"}, "/api/v1/upgrade/check", "", ""},
		{"upgrade settings show", []string{"upgrade", "settings", "show"}, "/api/v1/upgrade/settings", "", ""},
		{"upgrade release list", []string{"upgrade", "release", "list"}, "/api/v1/upgrade/releases", "", ""},
		{"upgrade show", []string{"upgrade", "show", "7"}, "/api/v1/tasks/7", "", ""},
		{"upgrade settings set", []string{"upgrade", "settings", "set", "--check-enabled", "--check-interval", "36h", "--fetch-enabled=false"}, "/api/v1/upgrade/settings", `{"checkEnabled":true,"checkIntervalSeconds":129600,"fetchEnabled":false}`, ""},
		{"upgrade settings set seconds", []string{"upgrade", "settings", "set", "--check-enabled", "--check-interval", "7200", "--fetch-enabled"}, "/api/v1/upgrade/settings", `{"checkEnabled":true,"checkIntervalSeconds":7200,"fetchEnabled":true}`, ""},
		{"upgrade settings set needs all three", []string{"upgrade", "settings", "set", "--check-enabled"}, "", "", ""},
		{"upgrade settings set bad interval", []string{"upgrade", "settings", "set", "--check-enabled", "--check-interval", "often", "--fetch-enabled"}, "", "", ""},
		{"upgrade release fetch", []string{"upgrade", "release", "fetch", "0.3.0"}, "/api/v1/upgrade/releases/0.3.0/fetch", "", ""},
		{"upgrade preflight", []string{"upgrade", "preflight", "0.3.0"}, "/api/v1/upgrade/preflight", `{"version":"0.3.0"}`, ""},
		{"upgrade start", []string{"upgrade", "start", "0.3.0", "--confirm", "0.3.0", "--confirm-backup", "--accept-outage", "2,3", "--accept-visibility-gap"}, "/api/v1/upgrade/runs", `{"version":"0.3.0","confirm":"0.3.0","confirmBackup":true,"acceptOutageGroups":[2,3],"acceptVisibilityGap":true}`, ""},
		{"upgrade start needs the backup confirmation", []string{"upgrade", "start", "0.3.0", "--confirm", "0.3.0"}, "", "", ""},
		{"upgrade start needs the typed version", []string{"upgrade", "start", "0.3.0", "--confirm-backup"}, "", "", ""},
		{"upgrade pause", []string{"upgrade", "pause", "41"}, "/api/v1/upgrade/runs/41/pause", "", ""},
		{"upgrade resume", []string{"upgrade", "resume", "41"}, "/api/v1/upgrade/runs/41/resume", "", ""},
		{"upgrade cancel", []string{"upgrade", "cancel", "41", "--confirm", "0.3.0"}, "/api/v1/upgrade/runs/41/cancel", `{"confirm":"0.3.0"}`, ""},
		{"upgrade cancel needs the typed version", []string{"upgrade", "cancel", "41"}, "", "", ""},
		{"upgrade state clear", []string{"upgrade", "state", "clear"}, "/api/v1/upgrade/state/clear", `{}`, ""},
		{"upgrade state clear forced", []string{"upgrade", "state", "clear", "--force", "--confirm", "0.3.0", "--server", "s3,s4"}, "/api/v1/upgrade/state/clear", `{"force":true,"confirm":"0.3.0","servers":["s3","s4"]}`, ""},
		{"upgrade state restore-primaries", []string{"upgrade", "state", "restore-primaries", "--yes"}, "/api/v1/upgrade/state/restore-primaries", "", ""},
		{"upgrade key list", []string{"upgrade", "key", "list"}, "/api/v1/upgrade/keys", "", ""},
		{"upgrade key add without endorsement", []string{"upgrade", "key", "add", "--key-string", "kingres-release-key:AAAA"}, "/api/v1/upgrade/keys", `{"key":"kingres-release-key:AAAA"}`, ""},
		{"upgrade key add with endorsement", []string{"upgrade", "key", "add", "--key-string", "kingres-release-key:AAAA", "--endorsement-file", "-"}, "/api/v1/upgrade/keys", `{"key":"kingres-release-key:AAAA","endorsement":"statement text\n"}`, "statement text\n"},
		{"upgrade key retire", []string{"upgrade", "key", "retire", strings.Repeat("ab", 32), "--statement-file", "-"}, "/api/v1/upgrade/keys/" + strings.Repeat("ab", 32) + "/retire", `{"statement":"retire text\n"}`, "retire text\n"},
		{"upgrade key retire needs the statement", []string{"upgrade", "key", "retire", strings.Repeat("ab", 32)}, "", "", ""},
		{"preload show", []string{"preload", "show"}, "/api/v1/cluster/preload", "", ""},
		{"preload servers", []string{"preload", "servers"}, "/api/v1/cluster/preload", "", ""},
		{"task resume", []string{"task", "resume", "7"}, "/api/v1/tasks/7/resume", "", ""},
		{"warmup show", []string{"warmup", "show"}, "/api/v1/warmup", "", ""},
		{"warmup settings", []string{"warmup", "settings"}, "/api/v1/warmup/settings", "", ""},
		{"warmup settings-set switches", []string{"warmup", "settings-set", "--enabled=true", "--manual=true", "--wal-move=false"}, "/api/v1/warmup/settings", `{"enabled":true,"manual":{"enabled":true},"walMove":{"enabled":false}}`, ""},
		{"warmup settings-set limits", []string{"warmup", "settings-set", "--limits", "{\"chunkBlocks\":512}", "--generation", "3"}, "/api/v1/warmup/settings", `{"generation":3,"limits":{"chunkBlocks":512}}`, ""},
		{"warmup pause-all", []string{"warmup", "pause-all", "--minutes", "30"}, "/api/v1/warmup/pause-all", `{"minutes":30}`, ""},
		{"warmup server-set", []string{"warmup", "server-set", "10.0.0.11", "--budget-percent", "40", "--memory-ceiling-percent", "45"}, "/api/v1/warmup/servers/10.0.0.11/settings", `{"budgetPercent":40,"memoryCeilingPercent":45}`, ""},
		{"warmup databases", []string{"warmup", "databases"}, "/api/v1/warmup/databases", "", ""},
		{"warmup database-set", []string{"warmup", "database-set", "sales", "--enabled=true"}, "/api/v1/warmup/databases/sales", `{"enabled":true}`, ""},
		{"warmup database-set revoke", []string{"warmup", "database-set", "sales", "--enabled=true", "--revoke-public=true"}, "/api/v1/warmup/databases/sales", `{"enabled":true,"revokePublic":true}`, ""},
		{"warmup tables", []string{"warmup", "tables", "--state", "belowTarget"}, "/api/v1/warmup/tables?state=belowTarget", "", ""},
		{"warmup policy show", []string{"warmup", "policy", "show", "sales/public.orders"}, "/api/v1/databases/sales/schemas/public/tables/orders/warm-policy", "", ""},
		{"warmup policy set", []string{"warmup", "policy", "set", "sales/public.orders", "--priority", "200", "--toast=true"}, "/api/v1/databases/sales/schemas/public/tables/orders/warm-policy", `{"options":{"priority":200,"toast":true}}`, ""},
		{"warmup policy delete", []string{"warmup", "policy", "delete", "sales/public.orders", "--yes"}, "/api/v1/databases/sales/schemas/public/tables/orders/warm-policy", "", ""},
		{"warmup run", []string{"warmup", "run", "--policy", "1,2", "--force=true"}, "/api/v1/warmup/runs", `{"policyIds":[1,2],"force":true}`, ""},
		{"warmup runs", []string{"warmup", "runs", "--state", "paused"}, "/api/v1/warmup/runs?state=paused", "", ""},
		{"warmup run-pause", []string{"warmup", "run-pause", "9"}, "/api/v1/warmup/runs/9/pause", "", ""},
		{"this-server settings", []string{"this-server", "settings"}, "/api/v1/this-server/settings", "", ""},
		{"this-server memory-set", []string{"this-server", "memory-set", "--quota-megabytes", "4096", "--memory-profile", "cache"}, "/api/v1/this-server/settings", `{"memoryQuota":{"profile":"cache","totalMegabytes":4096}}`, ""},
		{"this-server memory-set custom", []string{"this-server", "memory-set", "--quota-megabytes", "4096", "--memory-profile", "custom", "--custom", `{"sharedBuffers":0.3,"effectiveCacheSize":0.5,"maintenanceWorkMem":0.05,"maintenanceWorkMemMaxMB":512}`}, "/api/v1/this-server/settings", `{"memoryQuota":{"custom":{"effectiveCacheSize":0.5,"maintenanceWorkMem":0.05,"maintenanceWorkMemMaxMB":512,"sharedBuffers":0.3},"profile":"custom","totalMegabytes":4096}}`, ""},
		{"this-server memory-set needs the quota", []string{"this-server", "memory-set", "--memory-profile", "cache"}, "", "", ""},
		{"server wal-directory", []string{"server", "wal-directory", "10.0.0.11"}, "/api/v1/servers/10.0.0.11/wal-directory", "", ""},
		{"server wal-move", []string{"server", "wal-move", "10.0.0.11", "--directory", "/var/lib/kingres/wal", "--acknowledge-downtime=true", "--yes"}, "/api/v1/servers/10.0.0.11/wal-directory/move", `{"acknowledgeDowntime":true,"directory":"/var/lib/kingres/wal"}`, ""},
		{"preload plan", []string{"preload", "plan", "--libraries", "auto_explain,pg_prewarm"}, "/api/v1/cluster/preload/plan", `{"libraries":["auto_explain","pg_prewarm"]}`, ""},
		{"preload plan empty list", []string{"preload", "plan", "--libraries", ""}, "/api/v1/cluster/preload/plan", `{"libraries":[]}`, ""},
		{"preload check", []string{"preload", "check", "--libraries", "auto_explain"}, "/api/v1/cluster/preload/check", `{"libraries":["auto_explain"]}`, ""},
		{"config restart", []string{"config", "restart", "--acknowledge-downtime", "--servers", "a,b", "--yes"}, "/api/v1/config/restarts", `{"acknowledgeDowntime":true,"serverIds":["a","b"]}`, ""},
		{"config restart, acknowledgement in --data", []string{"config", "restart", "--data", `{"acknowledgeDowntime":true}`, "--yes"}, "/api/v1/config/restarts", `{"acknowledgeDowntime":true}`, ""},
		{"config restart, acknowledgement in --data with the servers flag", []string{"config", "restart", "--data", `{"acknowledgeDowntime":true}`, "--servers", "a", "--yes"}, "/api/v1/config/restarts", `{"acknowledgeDowntime":true,"serverIds":["a"]}`, ""},
		{"config restart refuses a false acknowledgement", []string{"config", "restart", "--acknowledge-downtime=false", "--yes"}, "", "", ""},
		{"config restart refuses a false acknowledgement in --data", []string{"config", "restart", "--data", `{"acknowledgeDowntime":false}`, "--yes"}, "", "", ""},
		{"config restart needs the acknowledgement", []string{"config", "restart", "--yes"}, "", "", ""},
		{"preload set", []string{"preload", "set", "--libraries", "auto_explain", "--restart", "--acknowledge-downtime", "--yes"}, "/api/v1/cluster/preload", `{"libraries":["auto_explain"],"restart":true,"acknowledgeDowntime":true}`, ""},
		{"preload set needs the list", []string{"preload", "set", "--yes"}, "", "", ""},
		{"api call", []string{"api", "call", "getServer", "--path", "serverId=a b"}, "/api/v1/servers/a%20b", "", ""},
		{"data flag", []string{"database", "create", "x", "--data", `{"general":{"owner":"o"},"name":"ignored"}`, "--buckets", "8"}, "/api/v1/databases", `{"name":"x","general":{"owner":"o"},"sharding":{"bucketCount":8}}`, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
				writeJSONBody(w, 200, `{"columns":[],"rows":[],"rowCount":0,"commandTag":"SELECT","durationMs":1,"truncated":false}`)
			})
			e := newEnv(t, f)
			e.stdin = c.stdin
			code, out, errs := e.run(c.args...)
			if c.path == "" {
				if code != ExitUsage {
					t.Fatalf("exit %d, want %d (usage)\n%s%s", code, ExitUsage, out, errs)
				}
				return
			}
			if code != ExitOK {
				t.Fatalf("exit %d\n%s%s", code, out, errs)
			}
			r := f.last()
			if r.Path != c.path {
				t.Errorf("path %q, want %q", r.Path, c.path)
			}
			if c.body == "" {
				if len(r.Body) != 0 {
					t.Errorf("unexpected body %s", r.Body)
				}
				return
			}
			if got, want := string(normJSON(t, r.Body)), string(normJSON(t, []byte(c.body))); got != want {
				t.Errorf("body\n got %s\nwant %s", got, want)
			}
		})
	}
}

func TestUsageErrors(t *testing.T) {
	f := newFake(t, nil)
	e := newEnv(t, f)
	for _, args := range [][]string{
		{"nosuch"},
		{"database"},
		{"database", "create"},
		{"database", "drop", "a", "b", "--yes"},
		{"table", "show", "no-slash"},
		{"table", "distribute", "db/s.t"},
		{"server", "failover", "s1"},
		{"login", "--password", "hunter2"},
		{"database", "list", "--no-such-flag"},
		{"database", "snapshot", "go-back", "sales", "7", "--yes"},
		{"database", "snapshot", "go-back", "sales", "7", "--method", "sideways", "--yes"},
		{"config", "apply"},
		{"config", "apply", "--set", "bogus"},
		{"config", "apply", "--set", "cluster:a"},
		{"config", "apply", "--set", "server:a=b"},
		{"api", "call", "noSuchOperation"},
		{"task", "show", "1", "--limit", "x"},
		{"database", "create", "x", "--data", "null"},
		{"rebalance", "plan", "--threshold", "NaN"},
		{"rebalance", "plan", "--threshold", "+Inf"},
		{"api", "call", "createDatabase", "--data", "null"},
		{"database", "update", "sales"},
		{"ledger", "settings-set"},
	} {
		code, out, errs := e.run(args...)
		if code != ExitUsage {
			t.Errorf("%v: exit %d, want usage\n%s%s", args, code, out, errs)
		}
		if !strings.Contains(errs, "kingres-cli:") {
			t.Errorf("%v: no message: %q", args, errs)
		}
	}
	if f.count() != 0 {
		t.Errorf("a usage error reached the server (%d requests)", f.count())
	}
}

func TestConfirmationNeedsYes(t *testing.T) {
	f := newFake(t, nil)
	e := newEnv(t, f)
	code, _, errs := e.run("database", "drop", "sales")
	if code != ExitUsage || !strings.Contains(errs, "--yes") {
		t.Fatalf("no tty, no --yes: exit %d %q", code, errs)
	}
	if f.count() != 0 {
		t.Fatal("the call was made without confirmation")
	}
	// On a terminal the operator is asked; "n" declines.
	e.tty = true
	e.stdin = "n\n"
	code, _, errs = e.run("database", "drop", "sales")
	if code != ExitCanceled || f.count() != 0 {
		t.Fatalf("declined: exit %d requests %d %q", code, f.count(), errs)
	}
	// A question without a place for the argument has no leftovers of the format.
	e.stdin = "n\n"
	code, _, errs = e.run("failover", "abandon", "--reason", "x")
	if code != ExitCanceled || strings.Contains(errs, "%!") || !strings.Contains(errs, "abandon the failover of the map group") || f.count() != 0 {
		t.Fatalf("question: exit %d %q", code, errs)
	}
	e.stdin = "y\n"
	code, _, _ = e.run("database", "drop", "sales")
	if code != ExitOK || f.count() != 1 {
		t.Fatalf("confirmed: exit %d requests %d", code, f.count())
	}
}

func TestPagesAreFollowed(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		switch r.URL.Query().Get("cursor") {
		case "":
			writeJSONBody(w, 200, `{"items":[{"id":1,"kind":"k","state":"done"}],"nextCursor":"c2"}`)
		case "c2":
			writeJSONBody(w, 200, `{"items":[{"id":2,"kind":"k","state":"done"}],"nextCursor":"c3"}`)
		default:
			writeJSONBody(w, 200, `{"items":[{"id":3,"kind":"k","state":"done"}],"nextCursor":null}`)
		}
	})
	e := newEnv(t, f)
	code, out, errs := e.run("task", "list", "--all", "--json")
	if code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	m := jsonOf(t, []byte(out))
	if items := m["items"].([]any); len(items) != 3 || m["nextCursor"] != nil {
		t.Fatalf("items %v next %v", items, m["nextCursor"])
	}
	// A single page shows the cursor to continue.
	code, out, _ = e.run("task", "list")
	if code != 0 || !strings.Contains(out, "more: --cursor c2") {
		t.Fatalf("one page: %d\n%s", code, out)
	}
}

func TestHelp(t *testing.T) {
	e := newEnv(t, newFake(t, nil))
	code, out, _ := e.run("help")
	if code != 0 || !strings.Contains(out, "Exit codes:") || !strings.Contains(out, "database") {
		t.Fatalf("help: %d\n%s", code, out)
	}
	code, out, _ = e.run("help", "database")
	if code != 0 || !strings.Contains(out, "database create") {
		t.Fatalf("help database: %d\n%s", code, out)
	}
	code, out, _ = e.run("database", "create", "-h")
	if code != 0 || !strings.Contains(out, "--buckets") || !strings.Contains(out, "--json") {
		t.Fatalf("command help: %d\n%s", code, out)
	}
	code, out, _ = e.run("--version")
	if code != 0 || !strings.HasPrefix(out, "kingres-cli ") {
		t.Fatalf("version: %d %q", code, out)
	}
	// A flag in front of the command is a global flag.
	code, _, _ = e.run("--json", "task", "list")
	if code != 0 {
		t.Fatalf("leading global flag: %d", code)
	}
}

func TestSecretFromFile(t *testing.T) {
	f := newFake(t, nil)
	e := newEnv(t, f)
	pf := filepath.Join(e.dir, "pw")
	if err := os.WriteFile(pf, []byte("s3cret\r\nsecond line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := e.run("role", "create", "app", "--password-file", pf)
	if code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	if got := jsonOf(t, f.last().Body)["password"]; got != "s3cret" {
		t.Fatalf("password %v", got)
	}
	if strings.Contains(out+errs, "s3cret") {
		t.Fatal("the password is in the output")
	}
	// From the environment.
	e.vars["KINGRES_ROLE_PASSWORD"] = "fromenv"
	e.run("role", "create", "app2")
	if got := jsonOf(t, f.last().Body)["password"]; got != "fromenv" {
		t.Fatalf("password %v", got)
	}
	// No secret at all: a role without a password.
	delete(e.vars, "KINGRES_ROLE_PASSWORD")
	e.run("role", "create", "app3", "--login=false")
	if _, ok := jsonOf(t, f.last().Body)["password"]; ok {
		t.Fatal("a password was sent that nobody gave")
	}
	// The server add needs its token: no file, no variable, no terminal.
	code, _, errs = e.run("server", "add", "10.0.0.9:8091", "--allow-unpinned")
	if code != ExitUsage || !strings.Contains(errs, "KINGRES_SETUP_TOKEN") {
		t.Fatalf("missing secret: %d %q", code, errs)
	}
	// An empty file is refused.
	empty := filepath.Join(e.dir, "empty")
	os.WriteFile(empty, nil, 0o600)
	if code, _, _ = e.run("server", "add", "h:1", "--allow-unpinned", "--setup-token-file", empty); code != ExitUsage {
		t.Fatalf("empty secret: %d", code)
	}
}

func TestGoldenOutputs(t *testing.T) {
	answers := map[string]string{
		"/api/v1/servers": `{"items":[
 {"id":"10.0.0.2","address":"10.0.0.2:8091","status":"live","version":"0.1.0","serverGroup":"rack1","instances":[{"id":1},{"id":2}],"isManagerLeader":true,"shouldHaveShards":true,"sizeBytes":1073741824},
 {"id":"10.0.0.3","address":"10.0.0.3:8091","status":"draining","version":null,"serverGroup":null,"instances":[{"id":3}],"isManagerLeader":false,"shouldHaveShards":false,"sizeBytes":null}]}`,
		"/api/v1/databases": `{"items":[{"name":"sales","status":"ready","sharding":{"enabled":true,"bucketCount":128},"replication":{"durability":"sync"},"ledger":{"mode":"appendOnly"},"stats":{"sizeBytes":5242880},"createdAt":"2026-11-01T10:00:00Z"},
 {"name":"crm","status":"creating","sharding":{"enabled":false,"bucketCount":null},"replication":{"durability":null},"ledger":{"mode":"off"},"stats":null,"createdAt":"2026-11-02T10:00:00Z"}]}`,
		"/api/v1/tasks/9": `{"id":9,"kind":"database.create","state":"failed","progress":{"percent":40,"currentStep":"Create the tables","steps":[]},"error":{"code":"sql_error","message":"relation \"t\" already exists"},
 "subject":{"type":"database","id":"sales"},"detail":null,"cancellable":false,"createdAt":"2026-11-28T10:00:00Z","updatedAt":"2026-11-28T10:01:00Z","createdBy":"root_admin"}`,
		"/api/v1/tasks": `{"items":[{"id":9,"kind":"database.create","state":"running","progress":{"percent":40},"subject":{"id":"sales"},"createdBy":"root_admin","updatedAt":"2026-11-28T10:01:00Z"},
 {"id":8,"kind":"rebalance","state":"done","progress":{"percent":100},"subject":null,"createdBy":"system","updatedAt":"2026-11-28T09:00:00Z"}],"nextCursor":null}`,
		"/api/v1/cluster": `{"name":"prod","health":"degraded","version":"0.1.0","databaseCount":2,"openAlerts":{"critical":1,"warning":2,"info":0,"partial":true,"missingServers":[{"serverId":"10.0.0.3","reason":"timeout"}]},"managerLeader":{"serverId":"10.0.0.2","address":"10.0.0.2:8091"},"mapGroupAvailable":true,
 "servers":{"live":1,"draining":1},"rebalance":{"needed":true,"running":false,"reasons":["serverAdded"]},"updatedAt":"2026-11-28T10:00:00Z"}`,
		"/api/v1/extensions": `{"revision":"abc","items":[{"name":"pg_trgm","summary":"Trigram similarity with GiST and GIN operator classes.","status":"supported","placement":"everywhere","bundled":true,"testedVersion":"1.6"},
 {"name":"dblink","summary":"Queries on other PostgreSQL servers from SQL.","status":"refused","placement":"everywhere","bundled":false,"testedVersion":null}]}`,
		"/api/v1/databases/sales/extensions": `{"items":[{"name":"pg_trgm","version":"1.6","schema":"public","state":"managed","targetVersion":null,"updateAvailable":false,"nodes":[]},
 {"name":"hstore","version":"1.7","schema":"public","state":"managed","targetVersion":"1.8","updateAvailable":true,"nodes":[]}],"partial":false,"missingServers":[]}`,
		"/api/v1/databases/sales/features": `{"databaseName":"sales","source":"extension","features":[{"feature":"sharding","state":"free","known":true,"inUseCount":3,"inUseObjects":[],"lockedBy":[],"lockReason":null,"basis":"catalog"},
 {"feature":"ledger","state":"locked","known":true,"inUseCount":0,"inUseObjects":[],"lockedBy":["pg_repack"],"lockReason":"a rewrite breaks the chain","basis":"catalog"}],"partial":false,"missingServers":[]}`,
		"/api/v1/alerts": `{"items":[{"id":3,"severity":"critical","state":"open","title":"Group without standby","serverId":null,"databaseName":"sales","raisedAt":"2026-11-28T08:00:00Z"}],"nextCursor":null}`,
	}
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if a, ok := answers[r.URL.Path]; ok {
			writeJSONBody(w, 200, a)
			return
		}
		problem(w, 404, "not_found", "no such answer")
	})
	e := newEnv(t, f)
	for _, c := range []struct {
		name string
		args []string
	}{
		{"server-list", []string{"server", "list"}},
		{"database-list", []string{"database", "list"}},
		{"task-show", []string{"task", "show", "9"}},
		{"task-list", []string{"task", "list"}},
		{"cluster-status", []string{"cluster", "status"}},
		{"alert-list", []string{"alert", "list"}},
		{"extension-catalog", []string{"extension", "catalog"}},
		{"database-extension-list", []string{"database", "extension", "list", "sales"}},
		{"database-feature-set", []string{"database", "feature-set", "sales"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, out, errs := e.run(c.args...)
			if code != 0 {
				t.Fatalf("exit %d %s", code, errs)
			}
			golden(t, c.name+".txt", out)
			code, out, _ = e.run(append(c.args, "--json")...)
			if code != 0 {
				t.Fatal(code)
			}
			golden(t, c.name+".json", out)
		})
	}
}

// The question of a going back is preceded by the text of the chosen method and by what is lost, from the plan (design 13.5), and only when the operator is asked: with
// --yes no plan is asked for (the plan makes every server write a few files).
func TestGoBackSaysTheLossOfTheChosenMethodBeforeItAsks(t *testing.T) {
	plan := `{"methods":[{"method":"swap","text":"snapshot 7 becomes the live database"},{"method":"copy","text":"a full copy of snapshot 7 becomes the live database"},{"method":"copyOpen","text":"the copy is made while the database stays in use"}],"lost":["Every write since the snapshot disappears."]}`
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if strings.HasSuffix(r.URL.Path, "/go-back-plan") {
			writeJSONBody(w, 200, plan)
			return
		}
		writeJSONBody(w, 202, `{"id":5,"kind":"database.snapshot.revert","state":"queued"}`)
	})
	e := newEnv(t, f)
	e.tty = true
	e.stdin = "n\n"
	code, _, errs := e.run("database", "snapshot", "go-back", "sales", "7", "--method", "copy-open")
	if code != ExitCanceled {
		t.Fatalf("declined: exit %d %q", code, errs)
	}
	for _, want := range []string{"Method copyOpen: the copy is made while the database stays in use", "Every write since the snapshot disappears", "Continue?"} {
		if !strings.Contains(errs, want) {
			t.Errorf("the output lacks %q:\n%s", want, errs)
		}
	}
	if strings.Contains(errs, "snapshot 7 becomes the live database") {
		t.Errorf("the text of another method is shown:\n%s", errs)
	}
	if f.count() != 1 || !strings.HasSuffix(f.last().Path, "/go-back-plan") {
		t.Fatalf("only the plan may be asked for before the answer: %d requests, last %s", f.count(), f.last().Path)
	}
	// With --yes nothing but the going back is sent.
	e.tty = false
	e.stdin = ""
	f2 := newFake(t, nil)
	e2 := newEnv(t, f2)
	if code, _, errs := e2.run("database", "snapshot", "go-back", "sales", "7", "--method", "swap", "--yes"); code != ExitOK || f2.count() != 1 {
		t.Fatalf("--yes: exit %d requests %d %q", code, f2.count(), errs)
	}
}

// The question of the going back of a table is preceded by what the plan says is lost, its refusals and its notes, and only when the operator is asked: with --yes no plan is
// asked for.
func TestTableGoBackSaysWhatIsLostBeforeItAsks(t *testing.T) {
	plan := `{"lost":["Every change made to public.orders since the snapshot is gone."],"warnings":["the estimate uses the slower speed"],"refusals":[{"code":"table_referenced","detail":"public.orders is referenced by a foreign key of public.items"}]}`
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if strings.HasSuffix(r.URL.Path, "/go-back-plan") {
			writeJSONBody(w, 200, plan)
			return
		}
		writeJSONBody(w, 202, `{"id":5,"kind":"table.snapshot.revert","state":"queued"}`)
	})
	e := newEnv(t, f)
	e.tty = true
	e.stdin = "n\n"
	code, _, errs := e.run("table", "snapshot", "go-back", "shop/public.orders", "7", "--no-keep-before")
	if code != ExitCanceled {
		t.Fatalf("declined: exit %d %q", code, errs)
	}
	for _, want := range []string{"Every change made to public.orders since the snapshot is gone", "table_referenced", "the estimate uses the slower speed", "Continue?"} {
		if !strings.Contains(errs, want) {
			t.Errorf("the output lacks %q:\n%s", want, errs)
		}
	}
	if f.count() != 1 || !strings.Contains(f.last().Path, "/go-back-plan") || !strings.Contains(f.last().Path, "keepBefore=false") {
		t.Fatalf("only the plan, for the going back that was asked, may be requested before the answer: %d requests, last %+v", f.count(), f.last())
	}
}

// The help of `task resume` says what the resume of a move that paused with a warning does (it removes the old WAL directory, and the cancel does not keep
// it): the console says the same before its Resume button.
func TestTaskResumeHelpSaysWhatAResumedWarningDoes(t *testing.T) {
	e := newEnv(t, newFake(t, nil))
	code, out, _ := e.run("task", "resume", "-h")
	if code != 0 || !strings.Contains(out, "removes the old WAL directory") || !strings.Contains(out, "Cancelling does not keep it either") ||
		!strings.Contains(out, "walMove.orphanMinutes") {
		t.Fatalf("help of task resume: %d\n%s", code, out)
	}
}
