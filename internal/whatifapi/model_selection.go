package whatifapi

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// This file names which TTFT and TPOT models priced a source, and why
// (whatif.SelectModels): a model a request or a flag asked for, else the
// model the fleet's class earns in whatif.ModelByClass, else the classic
// one. The table is empty, so a source that asks for no model is priced
// with the classic models and says each is not validated for its class.

// ModelSelections is which models priced a source's TTFT and TPOT
// percentiles, and why (InputsResponse, ReportResponse, BacktestResponse
// and DayPlanResponse.Models).
type ModelSelections struct {
	TTFT whatif.ModelSelection `json:"ttft"`
	TPOT whatif.ModelSelection `json:"tpot"`
}

// ClassOfEngines is the class of a fleet with or without a prefill role,
// read from the prefill engine, else the decode engine (either nil where
// the source holds none: those axes then read unknown).
func ClassOfEngines(hasPrefill bool, prefill, decode *EngineInfo) whatif.ModelClass {
	e := prefill
	if e == nil {
		e = decode
	}
	if e == nil {
		return whatif.ClassOf(hasPrefill, "", "")
	}
	return whatif.ClassOf(hasPrefill, e.MoE, e.Attention)
}

// ClassOfFleet is the class of the fleet the inputs read.
func ClassOfFleet(f FleetInfo) whatif.ModelClass {
	var prefill *EngineInfo
	if f.Prefill != nil {
		prefill = f.Prefill.Engine
	}
	return ClassOfEngines(f.Prefill != nil, prefill, f.Decode.Engine)
}

// byClass sets on req, an inputs request, each model sel chose by class
// that req did not ask for: the TTFT model with both its modes (the A4
// base's recipe), the TPOT model. It reports whether it set one.
func byClass(req *InputsRequest, sel ModelSelections) bool {
	set := false
	if !sel.TTFT.Asked && sel.TTFT.Model != "" && req.TTFTModel == "" {
		req.TTFTModel = sel.TTFT.Model
		req.RankMixtureKVHold, req.RankMixtureRemainderSpread = true, true
		set = true
	}
	if !sel.TPOT.Asked && sel.TPOT.Model != "" && req.TPOTModel == "" {
		req.TPOTModel = sel.TPOT.Model
		set = true
	}
	return set
}

// SelectModelsFor is the models a fleet of class c is priced with, from
// whatif.ModelByClass: askedTTFT and askedTPOT are the models a request or
// a flag named ("" none, "off" the classic model).
func SelectModelsFor(c whatif.ModelClass, askedTTFT, askedTPOT string) ModelSelections {
	ttft, tpot := whatif.SelectModels(c, askedTTFT, askedTPOT, whatif.ModelByClass)
	return ModelSelections{TTFT: ttft, TPOT: tpot}
}
