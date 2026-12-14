// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import java.io.ByteArrayInputStream;
import java.io.OutputStream;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.attribute.PosixFilePermissions;
import java.security.KeyStore;
import java.security.SecureRandom;
import java.security.cert.Certificate;
import java.security.cert.CertificateFactory;
import java.util.Base64;
import java.util.Collection;

/**
 * The root certificate of a source (PEM text in the start frame, never a path the user chose) as a trust store the driver
 * can read: a PKCS12 file with a random password, made in the runner's state directory with mode 0600 and removed when the
 * runner ends. Only certificates are accepted; a private key or anything else in the text is refused.
 */
final class TrustStore {
    private TrustStore() {}

    /** The made file and its password. */
    static final class Made {
        final Path path;
        final String password;

        Made(Path path, String password) {
            this.path = path;
            this.password = password;
        }
    }

    /** The runtime's own trust store. MariaDB Connector/J with a verifying ssl mode and no trust store accepted a self-signed server certificate (found in the MariaDB trials of p25run3), so for MariaDB the runner always names a trust store: the source's root certificate when given, and this one otherwise. */
    static Made jvmDefault() {
        return new Made(Path.of(System.getProperty("java.home"), "lib", "security", "cacerts"), "changeit");
    }

    /** One file per distinct certificate text and process: every connection of the observer and the probe used to make a new one (M9). */
    private static final java.util.Map<String, Made> MADE = new java.util.HashMap<>();
    private static boolean swept;

    /** Removes the files of runners that are gone: a halt() skips the shutdown hooks that delete them, and a killed runner leaves them. The name carries the process id. */
    static synchronized void sweepStale(Path dir) {
        java.util.regex.Pattern pat = java.util.regex.Pattern.compile(".*-trust-([0-9]+)-.*\\.p12");
        try (java.util.stream.Stream<Path> s = Files.list(dir)) {
            for (Path f : (Iterable<Path>) s::iterator) {
                java.util.regex.Matcher m = pat.matcher(f.getFileName().toString());
                if (m.matches() && !ProcessHandle.of(Long.parseLong(m.group(1))).isPresent()) {
                    Files.deleteIfExists(f);
                }
            }
        } catch (Exception e) {
            // no directory yet, or not ours to list: nothing to sweep
        }
    }

    /** Deletes the files made by this process (the failure paths end with Runtime.halt, which runs no hook). */
    static synchronized void cleanup() {
        for (Made m : MADE.values()) {
            try {
                Files.deleteIfExists(m.path);
            } catch (Exception e) {
                // best effort
            }
        }
        MADE.clear();
    }

    static synchronized Made make(String pem, Path dir, String mirrorId) {
        String key = dir + "\n" + mirrorId + "\n" + pem;
        Made known = MADE.get(key);
        if (known != null && Files.exists(known.path)) {
            return known;
        }
        if (!swept) {
            swept = true;
            sweepStale(dir);
        }
        Made made = create(pem, dir, mirrorId);
        MADE.put(key, made);
        return made;
    }

    private static Made create(String pem, Path dir, String mirrorId) {
        if (pem == null || pem.isBlank() || pem.length() > 256 * 1024) {
            throw new Props.Rejected("sslRootCert is empty or too large");
        }
        if (pem.contains("PRIVATE KEY")) {
            throw new Props.Rejected("sslRootCert holds a private key");
        }
        try {
            CertificateFactory cf = CertificateFactory.getInstance("X.509");
            Collection<? extends Certificate> certs = cf.generateCertificates(new ByteArrayInputStream(pem.getBytes(StandardCharsets.US_ASCII)));
            if (certs.isEmpty() || certs.size() > 16) {
                throw new Props.Rejected("sslRootCert must hold between one and sixteen certificates");
            }
            KeyStore ks = KeyStore.getInstance("PKCS12");
            ks.load(null, null);
            int i = 0;
            for (Certificate c : certs) {
                ks.setCertificateEntry("root" + (i++), c);
            }
            byte[] rnd = new byte[24];
            new SecureRandom().nextBytes(rnd);
            String pw = Base64.getUrlEncoder().withoutPadding().encodeToString(rnd);
            Files.createDirectories(dir);
            Path f = Files.createTempFile(dir, mirrorId + "-trust-" + ProcessHandle.current().pid() + "-", ".p12", PosixFilePermissions.asFileAttribute(PosixFilePermissions.fromString("rw-------")));
            try (OutputStream os = Files.newOutputStream(f)) {
                ks.store(os, pw.toCharArray());
            }
            f.toFile().deleteOnExit();
            return new Made(f, pw);
        } catch (Props.Rejected e) {
            throw e;
        } catch (Exception e) {
            throw new Props.Rejected("sslRootCert is not a PEM certificate list");
        }
    }
}
