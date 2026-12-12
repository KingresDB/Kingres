// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdccutover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

// routerAcceptsFK says whether the router takes a foreign key between the target tables of the two ends. What is known (trial X18 on PostgreSQL 18 and 19, and the checks of
// kingres.create_distributed_table in kingres_shard): a distributed table may point at a reference table and at a distributed table of its colocation group when the key uses the
// distribution column of both tables; a reference table only at a reference table; a local table at a local or a reference table; a key from a distributed table to a local table
// is refused (0A000) and so is a key to a distributed table from any other kind. The tables of a mirror join the colocation group of their distribution column's type, so two
// distributed tables whose distribution columns have the same type are in one group; a key between columns of two types is not accepted here (reported, with the acknowledgement).
func routerAcceptsFK(fk cdccutover.SourceFK, t, rt cdcstore.TableRecord, ts, rs cdcnative.TableShape) bool {
	switch t.Kind {
	case "reference":
		return rt.Kind == "reference"
	case "distributed":
		switch rt.Kind {
		case "reference":
			return true
		case "distributed":
			tc, rc := distributionColumn(t, ts), distributionColumn(rt, rs)
			if tc == "" || rc == "" || len(fk.Columns) != len(fk.RefColumns) {
				return false
			}
			for i := range fk.Columns {
				if strings.EqualFold(fk.Columns[i], tc) && strings.EqualFold(fk.RefColumns[i], rc) && columnType(ts, tc) != "" && columnType(ts, tc) == columnType(rs, rc) {
					return true
				}
			}
		}
		return false
	}
	// a local table
	return t.Kind == "local" && (rt.Kind == "local" || rt.Kind == "reference")
}

func columnType(sh cdcnative.TableShape, name string) string {
	for _, c := range sh.Columns {
		if strings.EqualFold(c.Name, name) {
			return c.Type
		}
	}
	return ""
}
