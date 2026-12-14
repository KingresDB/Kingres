// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import io.debezium.config.CommonConnectorConfig;
import io.debezium.pipeline.notification.Notification;
import io.debezium.pipeline.notification.channels.NotificationChannel;
import java.util.function.Consumer;

/** The notification channel of the runner: snapshot progress goes to the runner's own handler (never to a file or a network). */
public final class KingresNotificationChannel implements NotificationChannel {
    static volatile Consumer<Notification> handler = n -> { };

    @Override
    public void init(CommonConnectorConfig config) { }

    @Override
    public String name() {
        return "kingres";
    }

    @Override
    public void send(Notification notification) {
        handler.accept(notification);
    }

    @Override
    public void close() { }
}
