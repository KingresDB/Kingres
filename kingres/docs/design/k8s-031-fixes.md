<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Kubernetes in 0.3.1: three fixes and the operator image (design note)

Status: decided by the owner on 2026-12-06 (the three fixes and the publication of the operator image); the choices inside each fix are recorded here. It amends [kubernetes-phase21.md](kubernetes-phase21.md) (section 13.1 step 6, 13.3 and the "Three points" after the operator build). The guide is [../guide/kubernetes-howto.md](../guide/kubernetes-howto.md).

The four things were found by writing the how-to guide against the code of the tag `kingres-0.3.0-pg18`: the operator image was not on Docker Hub although both charts default to it, the certificate had no name for the client Service, the operator deleted the first administrator's password, and an application could not make a first connection without a step in the console.

## 1. The certificate has the names of the client Service

`tlsca.Names` (the certificate that the operator makes, and so the one it checks for drift) and the `Certificate` of the chart for cert-manager listed the headless names, `localhost` and the console Service, and not `<name>-client`, the Service that the guide tells applications to use. `sslmode=verify-full` against it failed. Both now add `<name>-client`, `<name>-client.<namespace>` and `<name>-client.<namespace>.svc`, the same three forms as the console. `.svc.cluster.local` is not added (the cluster domain is not known to the chart); `tls.extraDnsNames` is for it.

An existing cluster: the operator compares the names of the leaf with the wanted names (`sameNames`) and reissues the leaf at its next pass; cert-manager reissues when the `Certificate` object changes (`helm upgrade`). The servers read the new files at their next certificate reload. A certificate that the person made (`tls.mode: secret`, the chart's own Secret) is the person's: the guide lists the names to put in it.

**Found on kind while the guide was run, and corrected here:** this fix does **not** reach PostgreSQL clients. After the formation each server serves on 5432 a certificate of the cluster's own CA (`pki/server.crt`, issued with the pod name, `localhost` and `127.0.0.1`), not the REST certificate; `sslmode=verify-full` against `<name>-client` still fails with "does not match host name", in 0.3.1 as in 0.3.0, and `verify-ca` (with `pki/ca.crt`, not `<name>-ca`) and `verify-full` against a pod name work. The Service does not serve port 8091, so the names in the REST certificate only matter to something that terminates or re-encrypts REST in front of it. Making the Service name part of the PostgreSQL certificate needs a setting in kingresd for extra names of the server certificate (the CSR names are checked by the cluster CA) and is **not done**; the names stay in the REST certificate because they are harmless and cheap. The decision is the owner's.

## 2. The first administrator's Secret is kept

The operator made `<prefix>-admin-bootstrap` when it was absent and deleted it when the formation completed (design 13.3). A person who had not read it in that minute had no password. **Decision: the operator keeps it, and never deletes it.**

Alternatives that were rejected: (a) delete after an acknowledgement (an annotation or a field to set): one more thing to know, and a person who does not know it has the same loss as before only later; (b) delete after a time: the same loss on a timer; (c) put the password in an Event or the status: worse than a Secret. A plain Secret holding an administrator's password is a real exposure, so the surprise is reduced and the risk is said: the condition `Formed` names the Secret and says to sign in, change the password and delete it; the guide says it in 5.2 and says that anyone who can read Secrets of the namespace is an administrator (the account `k8s_operator` has the same property). A Secret that the person made was never deleted and still is not. The Role of the operator no longer has `delete` on Secrets: nothing in the code deletes one (the cleanup keeps Secrets, K4), so the right would only be a way to lose one.

A cluster of 0.3.0 formed with a generated Secret has none left; the guide says that `k8s_operator` (a `kingres_admin`) is the way in.

## 3. A first application connection without a console step

Two gates close the path for an application, both by design, and both stay closed by default:

1. The NetworkPolicy admits to 5432 only the peers in `clientSelectors` (empty by default). This is the person's list; the guide now says it plainly, with an example, and puts it first.
2. The default network access rules admit password logins from loopback only, and `initial.networkRules` was refused by the chart, by the operator (CEL rule and Go check) and by the formation, because applying rules with `replaceNetworkAccess` needs the current revision of the page, which is not on the operator's table of operations.

**Decision: `initial.networkRules` is accepted, and the rules travel with the setup request of the first server, not through `replaceNetworkAccess`.** `initCluster` gets an optional member `networkRules`; the setup stores them as part of revision 1, after the default rules, and writes them to the first instance's access file. Servers that join take the rules from the cluster as they take every rule. Why this and not `replaceNetworkAccess` after the formation:

- The REST caller of `replaceNetworkAccess` is checked so that it cannot lock out its own address: the first rule that matches its user and its address must not be `reject`, and no match is a lock-out. The operator calls from a pod address that no rule of the person names, so every useful rule set would be refused (422), and a rule for the operator's pod would open the port to an administrator account. The setup has no caller to lock out.
- No read of the revision, no race with a person who is already in the console, nothing to record as "applied" (the formation record), and the same path for the chart's Job and the operator.
- It is applied exactly once, at the creation, which is what "initial" means everywhere else.

**What is accepted is narrow, because the rules are written before any administrator can look at them.** Each entry of the resource or the chart, `{source, description}`, becomes the one rule `hostssl`, all databases, all users, `source`, `scram-sha-256`: a TLS connection and a password, from a network. The setup (the one place that all callers pass) refuses a `type` other than `hostssl`, a method other than `scram-sha-256` or `cert`, `options`, `all` or anything that is not a CIDR, a network wider than /8 (IPv4) or /32 (IPv6) (the limits of `trustedProxyRanges`) and any IPv6 network that overlaps `::/8` (`::1`, the IPv4-mapped forms), host bits, a comment over 200 characters and more than 50 rules; the operator and the chart refuse the entries they build before the setup does (at most 16, the CRD pattern, `checkNetworkRuleSource`, the chart's `validate.yaml` and schema). With no entry nothing changes: the rules are the default ones, as in 0.3.0. `0.0.0.0/0` and `::/0` are refused on purpose; the person who really wants every address uses the console, where the lock-out check and the warning are.

**Reach.** A listed network can reach every role over TLS with a password, including `root_admin`, `k8s_operator` and the service role: pg_hba cannot exclude users from `all`. The guide, the CRD text, the chart values and NOTES say so and ask for narrow networks of trusted pods and strong passwords.

What it does not do: it does not change a cluster that is formed (the list is applied at creation; the CRD already refuses a change of `initial` after the formation); it does not open the NetworkPolicy (that is `clientSelectors`); it does not accept `gss`, `ldap`, `pam` or `reject` (they need the build check of every server, which the console does). `users: all` includes `kingres_admin` accounts: a network that holds untrusted pods should not be listed, and the NetworkPolicy should be the narrower of the two gates.

Contract: `InitClusterRequest.networkRules`, additive and optional (0.42.0, **a placeholder number** until the merge). `initCluster` is a setup operation: the console and `kingres-cli` do not use it (the CLI coverage table lists it as setup-only), so neither changes. The operator's client sends the member only when the list is not empty, and its request test validates the body against the schema of the contract.

CRD: the field `initial.networkRules` already existed and was refused by a rule `size(self) == 0`. The rule is gone and the field has bounds (`maxItems: 16`, `source` with a pattern and at most 64 characters, `description` at most 200). That is the whole change of the CRD: no new field. The CRD is a template of the operator chart, so `helm upgrade` of the operator chart replaces it.

## 4. The operator image is published

`kingres/operator:0.3.0` was published afterwards by hand from the tag, and `kingres/operator:<version>` is pushed with every release from 0.3.1 (the owner's decision). `release.sh` prints the steps (build from the tagged source with `operator/scripts/build-image.sh`, check the revision label, push `-amd64`, `-arm64` and the multi-architecture tag; no `latest`), `docs/dev/releases.md` has them, and a gate of `release.sh` refuses a release whose two Helm charts do not have `version` and `appVersion` equal to the release version, because the charts default the operator image tag to `appVersion` and a chart that still names the previous version installs the previous operator. The script still never logs in and never pushes.

## 5. Tests

Unit: `tlsca` names and the verification of every name; the controller keeps the Secret and the condition says where it is (the test of the formation, and the test that the user's Secret stays); the formation sends the rules to `initCluster` and sends none when there are none; the CRD and the Go validation accept a real network and refuse the whole internet, `/7`, a name, a mapped form and 17 entries; the client body is checked against the contract; the setup validation and the order of the stored rules (`internal/cluster`); the chart: refusals, the Job's `formation.json` with the rules, the goldens, the Role verbs without `delete`. The first real connection of an application with `sslmode=verify-full` and the formation with rules on a cluster is part of the guide's end-to-end run on kind (phase B of the work), and until it is run the guide marks those steps.
