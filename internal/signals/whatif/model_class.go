package whatif

import "fmt"

// This file chooses the latency models a fleet is priced with by its class:
// the TTFT model (the rank mixture's variant QueueRankMixtureNLLine with
// both its modes, or the planner's classic model) and the TPOT percentile
// model (the per-request distribution TPOTRenewalLognormal, or the classic
// percentiles). A model is used only on a class where it was shown better
// (ModelByClass); every other class is classic. An explicit flag or request
// overrides the table.
//
// It is shared so that the controller can read the same table later. The
// controller does not read it today; when it does, the read goes behind an
// slo switch its constructor turns off (issue #169).

// The class axes the table reads, with the class matrix's names (the class
// columns of the class-matrix study; issues #499 to #503).
const (
	// ClassAxisRoles is R: "pd" for a fleet with a prefill role, "agg" for
	// one without.
	ClassAxisRoles = "R"
	// ClassAxisMoE is M: "dense", "moe-tp", "moe-ep" or "unknown", the MoE
	// class of the prefill role's engine (the decode role's without one).
	ClassAxisMoE = "M"
	// ClassAxisAttention is A: "full", "mla", "sliding-window", "hybrid"
	// or "unknown", the same engine's attention kind.
	ClassAxisAttention = "A"
)

// ModelClass is a fleet's class on the axes the table reads. An axis
// nothing read is "unknown".
type ModelClass struct {
	Roles, MoE, Attention string
}

// axis is the class's value on one axis, "" for an axis it does not have.
func (c ModelClass) axis(name string) string {
	switch name {
	case ClassAxisRoles:
		return c.Roles
	case ClassAxisMoE:
		return c.MoE
	case ClassAxisAttention:
		return c.Attention
	}
	return ""
}

// String is the class as the class matrix names it: "R=pd M=dense A=full".
func (c ModelClass) String() string {
	return fmt.Sprintf("%s=%s %s=%s %s=%s", ClassAxisRoles, c.Roles, ClassAxisMoE, c.MoE, ClassAxisAttention, c.Attention)
}

// moeClassNames maps an engine's MoE class (capacity.MoEClass) onto the
// class matrix's M.
var moeClassNames = map[string]string{"dense": "dense", "moe-tensor-parallel": "moe-tp", "moe-expert-parallel": "moe-ep"}

// ClassOf is the class of a fleet with or without a prefill role, whose
// engine reads the MoE class and attention kind given (capacity.MoEClass
// and capacity.AttentionKind as strings; "" or "unknown" where none was
// read).
func ClassOf(hasPrefill bool, moe, attention string) ModelClass {
	c := ModelClass{Roles: "agg", MoE: "unknown", Attention: "unknown"}
	if hasPrefill {
		c.Roles = "pd"
	}
	if m, ok := moeClassNames[moe]; ok {
		c.MoE = m
	}
	if attention != "" {
		c.Attention = attention
	}
	return c
}

// ClassModels is one entry of the table: on every fleet whose class has
// Value on Axis, TTFT is priced with TTFT (QueueRankMixtureNLLine, with
// both its modes; "" the classic model) and the TPOT percentiles with TPOT
// (TPOTRenewalLognormal; "" the classic percentiles). Evidence cites the
// verdict that earned the entry: the A4 study's result for the class
// (class-matrix amendment-A4-v2-base.md).
type ClassModels struct {
	Axis, Value string
	TTFT        QueueModel
	TPOT        string
	Evidence    string
}

// ModelByClass is the table. It is empty: every class is priced with the
// classic models. An entry is added only from an A4 per-class verdict, in
// its own commit, citing that verdict. The first entry that matches a
// class wins, column by column.
var ModelByClass []ClassModels

// ModelSelection is which model priced one latency of a fleet, and why.
type ModelSelection struct {
	// Model is the model that priced (QueueRankMixtureNLLine,
	// TPOTRenewalLognormal, ...), "" for the classic one.
	Model string `json:"model"`
	// Class is the fleet's class (ModelClass.String).
	Class string `json:"class"`
	// Asked says a flag or a request chose the model, over the table.
	Asked bool `json:"asked,omitempty"`
	// Reason is the choice in words: "v2nl-line, validated for class R=pd",
	// "classic: v2nl-line not validated for this class", or the model
	// asked. Where the model chosen abstains, its own answer says so and
	// the classic figure stands.
	Reason string `json:"reason"`
}

// SelectModels is the TTFT and TPOT models a fleet of class c is priced
// with, from table: askedTTFT and askedTPOT are the models a flag or a
// request named ("" none; "off" the classic model), each overriding its
// column of the table.
func SelectModels(c ModelClass, askedTTFT, askedTPOT string, table []ClassModels) (ttft, tpot ModelSelection) {
	ttft = selectOne(c, askedTTFT, table, "v2nl-line", func(e ClassModels) string { return string(e.TTFT) })
	tpot = selectOne(c, askedTPOT, table, "TPOT v2", func(e ClassModels) string { return e.TPOT })
	return ttft, tpot
}

// selectOne is one column's choice: name is the column's model in words.
func selectOne(c ModelClass, asked string, table []ClassModels, name string, column func(ClassModels) string) ModelSelection {
	s := ModelSelection{Class: c.String()}
	if asked != "" {
		s.Asked = true
		if asked == "off" {
			s.Reason = "classic, asked"
			return s
		}
		s.Model, s.Reason = asked, asked+", asked"
		return s
	}
	for _, e := range table {
		if m := column(e); m != "" && c.axis(e.Axis) == e.Value {
			s.Model = m
			s.Reason = fmt.Sprintf("%s, validated for class %s=%s", name, e.Axis, e.Value)
			if e.Evidence != "" {
				s.Reason += " (" + e.Evidence + ")"
			}
			return s
		}
	}
	s.Reason = "classic: " + name + " not validated for this class"
	return s
}
