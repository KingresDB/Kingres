// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package cli

import (
	"encoding/json"
	"fmt"
)

// The commands of the extension management of phase 15 (contract 0.35.0): the catalogue of the registry, the extensions of a database, the catalogue with
// switches, the feature set and the cluster-wide preload list. A change that starts a task (install, update, remove, set and check of the preload list)
// answers with the task, and --wait follows it as for every other command.

var extArg = ArgSpec{Name: "EXTENSION", Path: "extensionName"}

// preloadLibs is the list of the preload commands. An empty value is an empty list ("--libraries ”" means no extra library).
func preloadLibs(help string) FlagSpec {
	return FlagSpec{Name: "libraries", Body: "libraries", Kind: "list", Help: help, Required: true}
}

// warnTrigramLocale tells whoever installs pg_trgm in a database of the C locale what it will not do there. It warns only: the install goes on, and a
// database that cannot be read is left to the install itself to report.
func warnTrigramLocale(c *Ctx, args []string, _ *Request) error {
	if len(args) < 2 || args[1] != "pg_trgm" {
		return nil
	}
	resp, err := c.Call("getDatabase", Request{Path: map[string]string{"databaseName": args[0]}})
	if err != nil {
		return nil
	}
	var db struct {
		General struct {
			LcCtype string `json:"lcCtype"`
		} `json:"general"`
	}
	if json.Unmarshal(resp.Body, &db) == nil && (db.General.LcCtype == "C" || db.General.LcCtype == "POSIX") {
		fmt.Fprintf(c.App.Stderr, "Warning: the character type of %s is %s: pg_trgm finds no trigrams in text that is not ASCII (Persian, Arabic, Cyrillic, Greek, CJK and so on), so similarity is 0 and %% matches nothing. "+
			"The locale cannot be changed later; a new database can take C.utf8 (byte order kept) with --lc-collate and --lc-ctype.\n", args[0], db.General.LcCtype)
	}
	return nil
}

var extensionSpecs = []Spec{
	{Name: "extension catalog", Short: "the extensions that the registry of this KingresDB lists, with their status and placement", Op: "listExtensionCatalog", Items: "items",
		Cols: []Col{{Head: "name", Path: "name"}, {Head: "status", Path: "status"}, {Head: "placement", Path: "placement"}, {Head: "bundled", Path: "bundled"}, {Head: "tested", Path: "testedVersion"}, {Head: "summary", Path: "summary"}}},
	{Name: "extension show", Short: "one entry of the registry: what it is, versions, classes, preload libraries, limits, conflicts with other extensions, why it is refused", Op: "getExtensionCatalogEntry", Args: []ArgSpec{extArg}, Detail: renderExtension},
	{Name: "extension packages", Short: "the extension files that every server has, checked against the digests of the registry", Op: "getExtensionPackages"},
	{Name: "database extension list", Short: "the extensions installed in a database, on every server", Op: "listDatabaseExtensions", Args: []ArgSpec{dbArg}, Items: "items",
		Cols: []Col{{Head: "name", Path: "name"}, {Head: "version", Path: "version"}, {Head: "schema", Path: "schema"}, {Head: "state", Path: "state"}, {Head: "target", Path: "targetVersion"}, {Head: "update", Path: "updateAvailable"}}},
	{Name: "database extension install", Short: "install an extension of the registry in a database, on every server (an extension that exists on some servers only is completed on the others)", Op: "installDatabaseExtension", Async: true, Args: []ArgSpec{dbArg, {Name: "EXTENSION", Body: "name"}},
		Flags: []FlagSpec{bf("version", "version", "string", "a version of the registry (the default of the registry when left out)"), bf("schema", "schema", "string", "the schema of the extension (the schema of its control file when left out)"),
			bf("acknowledge-untrusted-language", "acknowledgeUntrustedLanguage", "string", "for a language: the identifier of its confirmation text ('database extension show EXTENSION' prints it as untrustedLanguageText). Functions in an untrusted language run with the rights of the server's service user, which can read the key of the certificate authority, the ledger signing keys and the credential files of this cluster"),
			bf("reason", "reason", "string", "for a language: why it is switched on (1 to 500 characters; it goes into the audit record)")},
		Prepare: warnTrigramLocale},
	{Name: "database extension update", Short: "update an installed extension to a version of the registry, on every server (a restore point is taken first)", Op: "updateDatabaseExtension", Async: true, Args: []ArgSpec{dbArg, extArg},
		Flags: []FlagSpec{{Name: "version", Body: "version", Kind: "string", Help: "the version to update to", Required: true}}, Confirm: "update an extension of the database %s on every server"},
	{Name: "database extension remove", Short: "drop an extension from a database on every server (never with CASCADE); --dry-run lists what depends on it", Op: "removeDatabaseExtension", Async: true, Args: []ArgSpec{dbArg, extArg},
		Flags: []FlagSpec{{Name: "dry-run", Query: "dryRun", Kind: "bool", Help: "only list what depends on the extension"}, qs("reason", "reason", "for an untrusted language: why it is switched off (it goes into the audit record)")}, Confirm: "drop an extension of the database %s on every server"},
	{Name: "database extension plan-switch", Short: "what turning an extension on or off would do, and what stops it (changes nothing)", Op: "planDatabaseExtensionSwitch", Args: []ArgSpec{dbArg, extArg},
		Flags: []FlagSpec{{Name: "state", Body: "state", Kind: "string", Help: "on or off", Required: true}, bf("version", "version", "string", "the version to plan for"), bf("schema", "schema", "string", "the schema to plan for")}},
	{Name: "database extension-catalogue", Short: "the catalogue of switches of a database: every extension with its colour, blockers and state on every server", Op: "getDatabaseExtensionCatalogue", Args: []ArgSpec{dbArg}, Items: "items",
		Cols: []Col{{Head: "name", Path: "name"}, {Head: "status", Path: "status"}, {Head: "installed", Path: "installed"}, {Head: "version", Path: "version"}, {Head: "scope", Path: "scope"}, {Head: "digests", Path: "digestState"}}},
	{Name: "database feature-set", Short: "which features of KingresDB a database uses and which are locked by an extension", Op: "getDatabaseFeatureSet", Args: []ArgSpec{dbArg}, Items: "features",
		Cols: []Col{{Head: "feature", Path: "feature"}, {Head: "state", Path: "state"}, {Head: "known", Path: "known"}, {Head: "in use", Path: "inUseCount"}, {Head: "lock", Path: "lockReason"}}},
	{Name: "preload show", Short: "the preload list of the cluster: the fixed libraries, the extra ones and what every server has", Op: "getPreloadLibraries"},
	{Name: "preload servers", Short: "the preload list of every server and how many of its instances are not as the list is (an instance that runs another list or is being copied); `preload show` has the instances of each server", Op: "getPreloadLibraries", Items: "servers",
		Cols: []Col{{Head: "server", Path: "serverId"}, {Head: "differs", Path: "differs"}, {Head: "pending restart", Path: "pendingRestart"}, {Head: "instances", Path: "instances", Fmt: "count"}, {Head: "running", Path: "running"}}},
	{Name: "preload plan", Short: "the order of the restarts that a new list of extra libraries would need (changes nothing)", Op: "planPreloadLibraries",
		Flags: []FlagSpec{preloadLibs("the complete list of extra libraries (comma separated; an empty value is none)")}},
	{Name: "preload check", Short: "check on every server that the libraries of a list can be loaded (starts a task, changes nothing)", Op: "checkPreloadLibraries", Async: true,
		Flags: []FlagSpec{preloadLibs("the complete list of extra libraries (comma separated; an empty value is none)")}},
	{Name: "preload set", Short: "write a new list of extra libraries on every server, and restart the instances in the safe order", Op: "setPreloadLibraries", Async: true,
		Flags: []FlagSpec{preloadLibs("the complete list of extra libraries (comma separated; an empty value is none)"), bf("restart", "restart", "bool", "restart the instances so that the list takes effect now"),
			bf("acknowledge-downtime", "acknowledgeDowntime", "bool", "accept that the restarts interrupt the instances")}, Confirm: "change the preload list of the cluster"},
}

func init() { specs = append(specs, extensionSpecs...) }
