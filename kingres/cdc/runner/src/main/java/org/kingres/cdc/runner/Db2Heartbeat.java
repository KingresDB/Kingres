// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
package org.kingres.cdc.runner;

import com.fasterxml.jackson.databind.node.ObjectNode;
import java.sql.Connection;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;


/**
 * The facts about the heartbeat table of a Db2 source (decision P25-19), read for the preflight of a mirror: the table exists with the two columns the connector's statement
 * uses (ID INTEGER, TS TIMESTAMP), the capture is on for it, its one row is there and the connector's user may update it. The runner only states the facts; the control plane
 * judges them and writes the refusal with the statements the administrator of the source must run.
 */
final class Db2Heartbeat {
    private Db2Heartbeat() {}

    /** Opens a connection that is not read only. */
    interface Opener {
        Connection open() throws SQLException;
    }

    static ObjectNode check(Connection c, Opener writer, long id, String table) throws SQLException {
        String[] sp = table.split("\\.");
        String schema = sp[0];
        String name = sp[1];
        ObjectNode o = Frames.JSON.createObjectNode();
        o.put("t", "heartbeatTable");
        o.put("id", id);
        o.put("table", table);
        StringBuilder detail = new StringBuilder();
        boolean exists = false;
        try (PreparedStatement ps = c.prepareStatement("SELECT TYPE, DATACAPTURE FROM SYSCAT.TABLES WHERE TABSCHEMA = ? AND TABNAME = ?")) {
            ps.setString(1, schema);
            ps.setString(2, name);
            try (ResultSet rs = ps.executeQuery()) {
                if (rs.next()) {
                    exists = "T".equals(rs.getString(1));
                    o.put("dataCapture", "Y".equals(rs.getString(2)));
                }
            }
        }
        o.put("exists", exists);
        boolean columnsOk = false;
        if (exists) {
            boolean idOk = false;
            boolean tsOk = false;
            try (PreparedStatement ps = c.prepareStatement("SELECT COLNAME, TYPENAME FROM SYSCAT.COLUMNS WHERE TABSCHEMA = ? AND TABNAME = ?")) {
                ps.setString(1, schema);
                ps.setString(2, name);
                try (ResultSet rs = ps.executeQuery()) {
                    while (rs.next()) {
                        String col = rs.getString(1).trim();
                        String type = rs.getString(2).trim();
                        idOk |= "ID".equals(col) && "INTEGER".equals(type);
                        tsOk |= "TS".equals(col) && "TIMESTAMP".equals(type);
                    }
                }
            }
            columnsOk = idOk && tsOk;
        }
        o.put("columnsOk", columnsOk);
        boolean captured = false;
        if (exists) {
            try (PreparedStatement ps = c.prepareStatement("SELECT COUNT(*) FROM ASNCDC.IBMSNAP_REGISTER WHERE SOURCE_OWNER = ? AND SOURCE_TABLE = ?")) {
                ps.setString(1, schema);
                ps.setString(2, name);
                try (ResultSet rs = ps.executeQuery()) {
                    captured = rs.next() && rs.getLong(1) > 0;
                }
            } catch (SQLException e) {
                detail.append("the capture's registration is not readable: ").append(e.getMessage()).append("; ");
            }
        }
        o.put("captured", captured);
        boolean seeded = false;
        boolean writable = false;
        if (exists && columnsOk) {
            try (Statement s = c.createStatement(); ResultSet rs = s.executeQuery("SELECT COUNT(*) FROM " + table + " WHERE ID = 1")) {
                seeded = rs.next() && rs.getLong(1) == 1;
            } catch (SQLException e) {
                detail.append("the table is not readable: ").append(e.getMessage()).append("; ");
            }
            // the right to update it: a statement that changes no row (the check of the authority is made when the statement is prepared), on a connection that is not read only, then rolled back
            try (Connection w = writer.open()) {
                w.setAutoCommit(false);
                try (Statement s = w.createStatement()) {
                    s.executeUpdate("UPDATE " + table + " SET TS = TS WHERE 1 = 0");
                    writable = true;
                } finally {
                    w.rollback();
                }
            } catch (SQLException e) {
                detail.append("the connector's user cannot update the table: ").append(e.getMessage()).append("; ");
            }
        }
        o.put("seeded", seeded);
        o.put("writable", writable);
        o.put("detail", detail.toString().trim());
        return o;
    }
}
