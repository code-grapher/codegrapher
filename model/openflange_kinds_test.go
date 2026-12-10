package model

import (
	"slices"
	"testing"
)

func TestOpenFlangeKindsExist(t *testing.T) {
	if LangOpenFlange != "openflange" {
		t.Errorf("LangOpenFlange = %q, want %q", LangOpenFlange, "openflange")
	}

	nodeKinds := map[NodeKind]string{
		KindFlowPipe:     "openflange_pipe",
		KindFlowPort:     "openflange_port",
		KindFlow:         "openflange_flow",
		KindFlowContract: "openflange_contract",
	}
	for k, want := range nodeKinds {
		if string(k) != want {
			t.Errorf("node kind = %q, want %q", k, want)
		}
		if !slices.Contains(NodeKinds, k) {
			t.Errorf("node kind %q missing from NodeKinds slice", k)
		}
	}

	edgeKinds := map[EdgeKind]string{
		EdgeProduces:          "produces",
		EdgeConsumes:          "consumes",
		EdgeFlowsTo:           "flows_to",
		EdgeGuarantees:        "guarantees",
		EdgeExpects:           "expects",
		EdgeReferencesMeaning: "references_meaning",
		EdgeReferencesSpec:    "references_spec",
	}
	for k, want := range edgeKinds {
		if string(k) != want {
			t.Errorf("edge kind = %q, want %q", k, want)
		}
	}
}
