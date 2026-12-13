// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"reflect"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

// Oracle's connector writes a flush table to its source: the preflight must ask for the acknowledgement (the runner refuses the start without it), and the start frame must carry
// the acknowledgements that the mirror was started with. Found by the end-to-end trial on Oracle: the report never named the item and the start frame never carried one.
func TestOracleConnectorWritesIsAnAcknowledgementItem(t *testing.T) {
	it, ok := writesToSourceItem("oracle")
	if !ok || it.Severity != cdcnative.SevAcknowledge || cdcnative.AckCode(it.ID, it.Subject) != "connector_writes:oracle" {
		t.Fatalf("oracle: %+v %v", it, ok)
	}
	for _, k := range []string{"mysql", "mariadb", "sqlserver", "db2", "postgres"} {
		if _, ok := writesToSourceItem(k); ok {
			t.Errorf("%s: the connector does not write to the source", k)
		}
	}
}

func TestMirrorAcksAreTheConnectorsOwnAcknowledgements(t *testing.T) {
	m := cdcstore.Mirror{Options: []byte(`{"acknowledge":["no_gtid","connector_writes:oracle","type:SRC.ITEMS.LABEL:codepage"]}`)}
	if got, want := MirrorAcks(m), []string{"connector_writes:oracle"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
	if got := MirrorAcks(cdcstore.Mirror{}); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}
