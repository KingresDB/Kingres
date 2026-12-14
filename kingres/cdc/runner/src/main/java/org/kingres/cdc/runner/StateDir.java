// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

/** The directory that holds the runner's history and trust store: the system property kingres.cdc.state (tests), else STATE_DIRECTORY (the unit and the launcher). There is no default: a runner that does not know its directory refuses to start instead of writing into the working directory. */
final class StateDir {
    private StateDir() {
    }

    static String get() {
        String d = System.getProperty("kingres.cdc.state");
        if (d == null || d.isEmpty()) {
            d = System.getenv("STATE_DIRECTORY");
        }
        if (d == null || d.isEmpty()) {
            throw new IllegalArgumentException("STATE_DIRECTORY is not set: the runner keeps its history and trust store there and does not default to the working directory");
        }
        return d;
    }
}
