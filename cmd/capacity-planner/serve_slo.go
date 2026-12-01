package main

import (
	"flag"
	"strings"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// Serve's SLO flags: the SLO a source whose scaling policy sets none starts
// from on the page, in place of the page's own 1 s TTFT p90 and 50 ms TPOT
// mean. A source's policy still wins, and a page user can still set any
// other target.
const (
	serveTTFTTargetFlag = "ttft-target"
	serveTPOTTargetFlag = "tpot-target"
)

// serveSLO is --ttft-target and --tpot-target as given, and what they read.
type serveSLO struct {
	ttft, tpot string
}

// register adds the flags to fs.
func (s *serveSLO) register(fs *flag.FlagSet) {
	fs.StringVar(&s.ttft, serveTTFTTargetFlag, "", "the TTFT target a source whose scaling policy sets none starts from on the page, as 8s@p90 (p90 when no statistic is given); default the page's 1s@p90")
	fs.StringVar(&s.tpot, serveTPOTTargetFlag, "", "the TPOT target a source whose scaling policy sets none starts from on the page, as 50ms or 60ms@p90 (the mean when no statistic is given); default the page's 50ms mean")
}

// objectives is the two targets as policy objectives, nil where a flag is
// not given, marked as the server's; an unreadable value is a usage error.
func (s *serveSLO) objectives() (ttft, tpot *whatifapi.PolicyObjective, err error) {
	if ttft, err = serveObjective(serveTTFTTargetFlag, s.ttft, "p90"); err != nil {
		return nil, nil, err
	}
	if tpot, err = serveObjective(serveTPOTTargetFlag, s.tpot, "mean"); err != nil {
		return nil, nil, err
	}
	return ttft, tpot, nil
}

// serveObjective reads one target flag, its statistic stat where it names
// none.
func serveObjective(name, value, stat string) (*whatifapi.PolicyObjective, error) {
	if value == "" {
		return nil, nil
	}
	if !strings.Contains(value, "@") {
		value += "@" + stat
	}
	o, err := objectiveOf(name, value)
	if err != nil {
		return nil, err
	}
	if err := whatifapi.CheckStatistic(o.Statistic); err != nil {
		return nil, usagef("--%s %q: %v", name, value, err)
	}
	return &whatifapi.PolicyObjective{Statistic: o.Statistic, Seconds: *o.Target, From: whatifapi.PolicyFromServer}, nil
}

// withServerSLO is p with the server's targets where the source's policy
// sets none.
func withServerSLO(p whatifapi.PolicyInfo, ttft, tpot *whatifapi.PolicyObjective) whatifapi.PolicyInfo {
	if p.TTFT == nil && ttft != nil {
		o := *ttft
		p.TTFT = &o
	}
	if p.TPOT == nil && tpot != nil {
		o := *tpot
		p.TPOT = &o
	}
	return p
}
