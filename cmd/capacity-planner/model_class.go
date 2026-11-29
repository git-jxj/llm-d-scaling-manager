package main

import (
	"flag"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The latency models by class (whatif.ModelByClass): where
// --experimental-ttft or --experimental-tpot is not given, backtest,
// at-replicas and day-plan price the fleet with the model its class earns
// in the table, as serve does (whatifapi.SelectModelsFor), and say which
// model priced and why. An explicit flag, =off included, overrides the
// table. The table is empty, so today every class is priced with the
// classic models.

// modelOff is the value of --experimental-ttft and --experimental-tpot
// that asks for the classic model, over the table.
const modelOff = "off"

// modelChoice is one command's latency model flags as given: whether each
// flag was given, and what it asked.
type modelChoice struct {
	ttftGiven, tpotGiven bool
	// ttftModel is the TTFT model the flag asked (whatif.QueueRankMixture or
	// QueueRankMixtureNLLine), modelOff for any other value (the classic
	// model, its switches included).
	ttftModel string
	// tpotModel is the TPOT model the flag asked, modelOff for =off.
	tpotModel string
}

// asked is the models c asked for, as whatif.SelectModels reads them: ""
// where a flag was not given.
func (c modelChoice) asked() (ttft, tpot string) {
	if c.ttftGiven {
		ttft = c.ttftModel
	}
	if c.tpotGiven {
		tpot = c.tpotModel
	}
	return ttft, tpot
}

// modelChoiceOf is c from the flags given (given; nil none), the TTFT
// flag's fields and the TPOT flag's model (experimentalTPOTOf; "" for
// =off). A model set is a model asked, whatever given says.
func modelChoiceOf(given func(string) bool, rankMixture, nlLine bool, tpotModel string) modelChoice {
	if given == nil {
		given = func(string) bool { return false }
	}
	c := modelChoice{ttftGiven: given(experimentalTTFTFlag) || rankMixture, tpotGiven: given(experimentalTPOTFlag) || tpotModel != "",
		ttftModel: modelOff, tpotModel: modelOff}
	if rankMixture {
		c.ttftModel = rankMixtureModel(nlLine)
	}
	if tpotModel != "" {
		c.tpotModel = tpotModel
	}
	return c
}

// selectModels is the models a fleet of the class given is priced with, c
// as given.
func (c modelChoice) selectModels(class whatif.ModelClass) whatifapi.ModelSelections {
	ttft, tpot := c.asked()
	return whatifapi.SelectModelsFor(class, ttft, tpot)
}

// byClassTTFT says sel chose the TTFT variant by class, for a command
// whose flag was not given: the command then prices it with both its
// modes, as the table's recipe is.
func byClassTTFT(sel whatifapi.ModelSelections) bool {
	return !sel.TTFT.Asked && sel.TTFT.Model == string(whatif.QueueRankMixtureNLLine)
}

// byClassTPOT is the TPOT model sel chose by class, "" where it chose
// none or the flag was given.
func byClassTPOT(sel whatifapi.ModelSelections) string {
	if sel.TPOT.Asked {
		return ""
	}
	return sel.TPOT.Model
}

// byClass sets backtest's flags to the models the test fleet's class
// earns, each whose flag was not given (the TTFT variant with both its
// modes), and is the choice, for the answer to name.
func (f *backtestFlags) byClass(test *whatifapi.Resolved) whatifapi.ModelSelections {
	tpot, _ := experimentalTPOTOf(f.experimentalTPOT)
	sel := modelChoiceOf(givenIn(f.set), f.rankMixtureTTFT, f.rankMixtureNLLine, tpot).selectModels(whatifapi.ClassOfFleet(test.Inputs.Fleet))
	if byClassTTFT(sel) {
		f.rankMixtureTTFT, f.rankMixtureNLLine = true, true
		f.rankMixtureKVHold, f.rankMixtureRemainderSpread = true, true
	}
	if m := byClassTPOT(sel); m != "" {
		f.experimentalTPOT = tpotFlagOf(m)
	}
	return sel
}

// withoutRecording is sel where no recording names the source (a
// --prometheus window): at-replicas and day-plan fit the models on a
// recording only, so a model the class earns is not fitted, and the
// classic one prices.
func withoutRecording(sel whatifapi.ModelSelections) whatifapi.ModelSelections {
	for _, s := range []*whatif.ModelSelection{&sel.TTFT, &sel.TPOT} {
		if !s.Asked && s.Model != "" {
			s.Model, s.Reason = "", "classic: "+s.Reason+", but the model fits on a --recording only"
		}
	}
	return sel
}

// tpotFlagOf is the --experimental-tpot value that asks for model.
func tpotFlagOf(model string) string {
	if model == whatif.TPOTPerLengthMixture {
		return experimentalTPOTV2Mix
	}
	return experimentalTPOTV2
}

// givenIn is whether each flag in set was given.
func givenIn(set map[string]bool) func(string) bool {
	return func(name string) bool { return set[name] }
}

// givenOn is whether each flag was given on fs, once it is parsed.
func givenOn(fs *flag.FlagSet) func(string) bool {
	set := map[string]bool{}
	fs.Visit(func(fl *flag.Flag) { set[fl.Name] = true })
	return givenIn(set)
}

// byClass sets day-plan's flags to the models the fleet res read earns by
// its class, each whose flag was not given, and says whether it set one:
// the source is then read again with them (dayPlanFlags.resolve).
func (f *dayPlanFlags) byClass(res *whatifapi.Resolved) (whatifapi.ModelSelections, bool) {
	sel := modelChoiceOf(f.given, f.rankMixtureTTFT, f.rankMixtureNLLine, f.tpotModel).selectModels(whatifapi.ClassOfFleet(res.Inputs.Fleet))
	if f.recording == "" {
		return withoutRecording(sel), false
	}
	set := false
	if byClassTTFT(sel) {
		f.rankMixtureTTFT, f.rankMixtureNLLine = true, true
		f.rankMixtureFit.kvHold, f.rankMixtureFit.remainderSpread = true, true
		set = true
	}
	if m := byClassTPOT(sel); m != "" {
		f.tpotDistribution, f.tpotModel = true, m
		set = true
	}
	return sel, set
}
