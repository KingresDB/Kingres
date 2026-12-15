// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The checks of a backup repository answer with a message that starts with the code of the check
// (`repository_plain_directory_not_acknowledged: /srv/x is not a mount point; ...`). A person reads a sentence, so the code
// is replaced by one, and what the server added after the colon is kept.

const SENTENCE: Record<string, string> = {
  repository_plain_directory_not_acknowledged:
    'This directory is not a mounted disk or share. Tick the box under the directory to confirm that it is a plain directory, then add the repository again.',
  repository_not_ready: 'The repository is not ready.',
  repository_not_writable: 'The server cannot write to this directory.',
  repository_fs_unsafe: 'The file system of this directory is not safe for a repository.',
  repository_nfs_unsafe: 'The network file system of this directory is not safe for a repository.',
  repository_on_data_disk:
    'The directory is on the disk of the instances. Tick the box under the directory to use it anyway, or choose a mounted disk or share.',
}

/** The text with a leading `repository_...` code replaced by a sentence; any other text is returned as it is. */
export function plainRepositoryText(text: string): string {
  const m = /^(repository_[a-z0-9_]+)(?::\s*([\s\S]*))?$/.exec(text.trim())
  if (!m) return text
  const code = m[1] ?? ''
  const rest = (m[2] ?? '').trim()
  const lead =
    SENTENCE[code] ??
    `${code
      .replace(/^repository_/, 'Repository: ')
      .replace(/_/g, ' ')
      .replace(/^./, (c) => c.toUpperCase())}.`
  return rest === '' ? lead : `${lead} ${rest}`
}

/** A warning of a repository that exists (the code alone, as the server lists it) in a sentence that does not ask for a box to be ticked. */
const WARNING: Record<string, string> = {
  repository_on_data_disk:
    'The directory is on the disk of the instances: a copy beside the original is no protection against the loss of the disk or of the server.',
}
export function repositoryWarningText(text: string): string {
  return WARNING[text.trim()] ?? plainRepositoryText(text)
}
