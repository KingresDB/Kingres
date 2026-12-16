// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

// repoDeleteExplain is said before the question of "backup repository delete" on a terminal. When the cluster keeps the key of the repository (encryption shared-key) the delete
// releases it from the credential store, and the files that were sealed with it can then be read only with the recovery sheet: that is said first, in its own words.
func repoDeleteExplain(c *Ctx, args []string, _ Request) (string, error) {
	if len(args) < 1 {
		return "", nil
	}
	resp, err := c.Call("getBackupRepository", Request{Path: map[string]string{"repositoryId": args[0]}})
	if err != nil {
		return "", c.problem(err)
	}
	var repo struct {
		Encryption string `json:"encryption"`
	}
	if err := resp.JSON(&repo); err != nil || repo.Encryption != "shared-key" {
		return "", nil
	}
	return "The cluster keeps the key of this repository. Deleting the repository releases that key from the credential store: the sealed files that are still in the directory or the bucket can then be read only with the recovery sheet. Make sure you have it ('backup repository check-key' proves that you do) before you answer y.", nil
}
