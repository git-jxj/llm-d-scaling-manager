package itl

import (
	"math"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("LineRule", func() {
	// Run P's card and fit, as GPSErrorPct's specs: KVreq 4000 puts about 145
	// sequences in the cache at k 0.5, and KVreq 200 about 2900.
	var (
		m = Model{A: 0.0344, B: 0.00061}
		c = 1_163_136.0
		k = 0.5
	)

	It("is, as the zero rule, the analyzers' check: |predicted - observed| / observed x 100", func() {
		p := TokenRate(m, k, c, 4000)
		Expect(LineRule{}.TokenRate(m, k, c, 4000)).To(Equal(p))
		for _, observed := range []float64{p, p / 2, p * 1.1, p / 1.2} {
			got, ok := LineRule{}.ErrorPct(m, k, c, 4000, observed)
			Expect(ok).To(BeTrue())
			Expect(got).To(Equal(math.Abs(p-observed) / observed * 100))
			again, _ := GPSErrorPct(m, k, c, 4000, observed)
			Expect(again).To(Equal(got))
		}
		// An infinite observed rate is a comparison whose error is NaN, as it
		// was before the rule was shared; the planner never asks it.
		got, ok := LineRule{}.ErrorPct(m, k, c, 4000, math.Inf(1))
		Expect(ok).To(BeTrue())
		Expect(math.IsNaN(got)).To(BeTrue())
	})

	It("caps the sequences at MaxNumSeqs, and 0 caps nothing", func() {
		Expect(LineRule{MaxNumSeqs: 256}.TokenRate(m, k, c, 200)).To(Equal(256 / m.ITLAt(k)))
		Expect(LineRule{}.TokenRate(m, k, c, 200)).To(Equal(TokenRate(m, k, c, 200)))
		Expect(LineRule{MaxNumSeqs: 256}.TokenRate(m, k, c, 4000)).To(Equal(TokenRate(m, k, c, 4000)),
			"under the cap, the cap moves nothing")
	})

	It("keeps the sign only when asked", func() {
		p := TokenRate(m, k, c, 4000)
		signed, ok := LineRule{Signed: true}.ErrorPct(m, k, c, 4000, p*2)
		Expect(ok).To(BeTrue())
		Expect(signed).To(BeNumerically("~", -50, 1e-9), "a replica faster than its line reads below 0")
		unsigned, _ := LineRule{}.ErrorPct(m, k, c, 4000, p*2)
		Expect(unsigned).To(BeNumerically("~", 50, 1e-9))
	})

	It("is past the line above the threshold, by size, and at NaN", func() {
		Expect(LinePast(DefaultGPSMismatchThresholdPct)).To(BeFalse())
		Expect(LinePast(DefaultGPSMismatchThresholdPct + 1e-9)).To(BeTrue())
		Expect(LinePast(-DefaultGPSMismatchThresholdPct - 1e-9)).To(BeTrue())
		Expect(LinePast(math.NaN())).To(BeTrue())
	})

	It("compares nothing below the verification fill, with no rate, or with no line", func() {
		r := LineRule{MaxNumSeqs: 256, Signed: true}
		_, ok := r.ErrorPct(m, DefaultGPSMinKForVerification-0.01, c, 4000, 100)
		Expect(ok).To(BeFalse())
		_, ok = r.ErrorPct(m, math.NaN(), c, 4000, 100)
		Expect(ok).To(BeFalse())
		_, ok = r.ErrorPct(m, k, c, 4000, 0)
		Expect(ok).To(BeFalse())
		_, ok = r.ErrorPct(Model{}, k, c, 4000, 100)
		Expect(ok).To(BeFalse())
	})
})
