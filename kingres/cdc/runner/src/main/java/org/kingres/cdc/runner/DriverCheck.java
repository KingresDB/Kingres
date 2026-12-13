// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import java.io.IOException;
import java.io.InputStream;
import java.nio.file.DirectoryStream;
import java.nio.file.Files;
import java.nio.file.Path;
import java.security.MessageDigest;
import java.util.HashMap;
import java.util.List;
import java.util.Map;

/**
 * The check of the user-supplied drivers at the start of the runner (design section 12): every jar in a drivers directory
 * is on the class path, so every jar there must be one that the root-run driver script recorded, with the size and the
 * SHA-256 recorded. A jar that is not in the manifest, or that differs, stops the start with driver_digest_mismatch before
 * the connector (and the driver) is loaded.
 */
final class DriverCheck {
    private DriverCheck() {}

    static final class Mismatch extends RuntimeException {
        Mismatch(String m) {
            super(m);
        }
    }

    /** root: the package root (drivers/ and drivers.manifest below it). A root with no drivers directory has nothing to check. */
    static void verify(Path root) {
        Path drivers = root.resolve("drivers");
        if (!Files.isDirectory(drivers)) {
            return;
        }
        Map<String, String[]> manifest = new HashMap<>(); // kind/name -> {size, sha256}
        Path mf = root.resolve("drivers.manifest");
        try {
            if (Files.isRegularFile(mf)) {
                for (String line : Files.readAllLines(mf)) {
                    String[] f = line.split("\t", -1);
                    if (f.length >= 4) {
                        manifest.put(f[0] + "/" + f[1], new String[] {f[2], f[3]});
                    }
                }
            }
            for (String kind : List.of("mysql", "oracle", "db2")) {
                Path d = drivers.resolve(kind);
                if (!Files.isDirectory(d)) {
                    continue;
                }
                try (DirectoryStream<Path> ds = Files.newDirectoryStream(d)) {
                    for (Path j : ds) {
                        String key = kind + "/" + j.getFileName();
                        String[] want = manifest.get(key);
                        if (want == null) {
                            throw new Mismatch("the driver file " + key + " is not in the manifest");
                        }
                        if (Files.isSymbolicLink(j) || !Files.isRegularFile(j)) {
                            throw new Mismatch("the driver file " + key + " is not a regular file");
                        }
                        if (!String.valueOf(Files.size(j)).equals(want[0]) || !sha256(j).equalsIgnoreCase(want[1])) {
                            throw new Mismatch("the driver file " + key + " differs from the manifest");
                        }
                    }
                }
            }
        } catch (IOException e) {
            throw new Mismatch("the drivers cannot be read: " + e.getClass().getSimpleName());
        }
    }

    static String sha256(Path f) throws IOException {
        try (InputStream in = Files.newInputStream(f)) {
            MessageDigest md = MessageDigest.getInstance("SHA-256");
            byte[] b = new byte[65536];
            int n;
            while ((n = in.read(b)) > 0) {
                md.update(b, 0, n);
            }
            StringBuilder sb = new StringBuilder();
            for (byte x : md.digest()) {
                sb.append(String.format("%02x", x));
            }
            return sb.toString();
        } catch (java.security.NoSuchAlgorithmException e) {
            throw new IllegalStateException(e);
        }
    }
}
