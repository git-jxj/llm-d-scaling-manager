package steadystate

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// roleWiseSat is a saturation analyzer that reports
// saturation.SwitchRoleWiseScaleDown as on.
type roleWiseSat struct {
	*fakeAnalyzerWithResult
	on bool
}

func (s roleWiseSat) RoleWiseScaleDown() bool { return s.on }

// The engine hands the saturation analyzer's SwitchRoleWiseScaleDown to the
// optimizer's request; an analyzer without the method hands false. Dropping
// the assignment in collectV2ModelRequest fails the first case.
var _ = Describe("collectV2ModelRequest RoleWiseScaleDown", func() {
	collect := func(sat domain.Analyzer) bool {
		e := &Engine{analyzers: testAnalyzers(sat)}
		cfg := config.ScalingPolicy{ScaleUpThreshold: 0.85, ScaleDownBoundary: 0.70}
		req, err := e.collectV2ModelRequest(context.Background(), "m", "ns", nil, cfg,
			[]domain.VariantReplicaState{{VariantName: "p", Role: domain.RolePrefill}, {VariantName: "d", Role: domain.RoleDecode}},
			nil, nil, nil, nil, 0)
		ExpectWithOffset(1, err).NotTo(HaveOccurred())
		return req.RoleWiseScaleDown
	}
	fake := func() *fakeAnalyzerWithResult {
		return &fakeAnalyzerWithResult{analyzerName: domain.SaturationAnalyzerName, result: &domain.AnalyzerResult{}}
	}

	It("carries the switch on", func() {
		Expect(collect(roleWiseSat{fakeAnalyzerWithResult: fake(), on: true})).To(BeTrue())
	})
	It("carries the switch off", func() {
		Expect(collect(roleWiseSat{fakeAnalyzerWithResult: fake()})).To(BeFalse())
	})
	It("is off for an analyzer without the switch", func() {
		Expect(collect(fake())).To(BeFalse())
	})
})
