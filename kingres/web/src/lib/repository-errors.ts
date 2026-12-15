// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

/** The server passes the text of the operating system on ("lstat /x: no such file or directory"); say it in words. */
export function plainDirectoryError(message: string): string {
  const m = /lstat (.+): (no such file or directory|permission denied|not a directory)$/.exec(
    message,
  )
  if (!m) return message
  const [, path, why] = m
  if (why === 'no such file or directory')
    return `The directory ${path} does not exist. Create it on the servers (the same path on every server, owned by the user that runs kingresd) and add the repository again.`
  if (why === 'permission denied')
    return `The directory ${path} cannot be read by the user that runs kingresd. Give that user access to it and add the repository again.`
  return `${path} is not a directory. Give the path of a directory.`
}
