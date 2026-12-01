package whatif

import (
	"math"
	"time"
)

// The online latency learner's estimators (slo.SwitchOnlineLatency): each
// holds only exponentially forgotten sufficient statistics, so it is bounded
// in size whatever it has seen, ages as it learns, and gives the same answer
// in the controller, which feeds it the live series every cycle, and in a
// replay of a recording of those series, which feeds it the same cycles.

// OnlineZ80 is the standard normal quantile of a two-sided 80 % band
// (EstimateCoverage): an online band is its estimate times e^(±z sd).
const OnlineZ80 = 1.2816

// OnlineAnchor is an exponentially weighted mean of ln y with forgetting
// time constant Tau, and the weighted spread of each reading about the mean
// it was read against: the live operating point of a latency and its recent
// dispersion. The zero value with Tau set is empty.
//
// With Lag set, each reading is scored against the mean as it stood Lag
// before it, not the one just before: readings of overlapping windows (a
// router's 5-minute rate read every 15 s) agree with the last mean almost
// by construction, and a spread read off them is the spread of the next
// cycle, not of the next window. The spread is then the anchor's own
// one-Lag-ahead error, forgotten at VarTau (Tau where unset).
type OnlineAnchor struct {
	Tau, Lag, VarTau time.Duration
	// at is when it last observed; w the forgotten weight held and m the
	// weighted mean of ln y; v the weighted mean of the squared residuals,
	// wv their forgotten weight and nv their count; step the interval
	// between the last two scored readings.
	at    time.Time
	w, m  float64
	v, wv float64
	n, nv int
	vAt   time.Time
	step  time.Duration
	past  []anchorAt
}

// anchorAt is the anchor's mean at a time, kept for a lagged residual.
type anchorAt struct {
	at time.Time
	m  float64
}

// anchorMaxPast bounds the means an anchor keeps for its lag, and
// anchorPastStep thins them: one mean kept per Lag/anchorPastStep, so the
// history spans the lag at any cycle interval (a count alone, at a 1 s
// cycle, would never reach five minutes back) and 64 cover four lags.
const (
	anchorMaxPast  = 64
	anchorPastStep = 16
)

// anchorMaxLagFactor bounds how stale a lagged mean may be: a reading is
// scored only against a mean between Lag and twice Lag before it. After a
// gap (a restart, a run of excluded windows) the latest mean a lag old may
// be hours old, and the reading's distance from it is not the anchor's
// one-window-ahead error.
const anchorMaxLagFactor = 2

// Observe folds y (> 0, finite) read at now into the anchor; any other y,
// or a now before the last reading (a clock that went back), changes
// nothing.
func (a *OnlineAnchor) Observe(now time.Time, y float64) {
	if !(y > 0) || math.IsInf(y, 0) || a.n > 0 && now.Before(a.at) {
		return
	}
	ly := math.Log(y)
	if a.n == 0 {
		a.at, a.w, a.m, a.n = now, 1, ly, 1
		a.remember(now)
		return
	}
	// The mean the reading is scored against: Lag ago, or the last.
	ref, scored := a.m, true
	if a.Lag > 0 {
		ref, scored = a.lagged(now)
	}
	keep := forget(a.at, now, a.Tau)
	a.at = now
	w := a.w*keep + 1
	a.m += (ly - a.m) / w
	a.w = w
	a.n++
	a.remember(now)
	if !scored {
		return
	}
	r := ly - ref
	vtau := a.VarTau
	if vtau <= 0 {
		vtau = a.Tau
	}
	k := 1.0
	if a.nv > 0 {
		k = forget(a.vAt, now, vtau)
		a.step = now.Sub(a.vAt)
	}
	wv := a.wv*k + 1
	a.v = (a.v*a.wv*k + r*r) / wv
	a.wv, a.vAt = wv, now
	a.nv++
}

// remember keeps the mean at now for a lagged residual.
func (a *OnlineAnchor) remember(now time.Time) {
	if a.Lag <= 0 {
		return
	}
	if k := len(a.past); k > 0 && now.Sub(a.past[k-1].at) < a.Lag/anchorPastStep {
		return
	}
	a.past = append(a.past, anchorAt{now, a.m})
	if len(a.past) > anchorMaxPast {
		a.past = a.past[len(a.past)-anchorMaxPast:]
	}
}

// lagged is the latest mean kept at least Lag before now, and true only
// where it is at most anchorMaxLagFactor·Lag old; older ones are dropped.
func (a *OnlineAnchor) lagged(now time.Time) (float64, bool) {
	i := -1
	for j, p := range a.past {
		if now.Sub(p.at) >= a.Lag {
			i = j
		}
	}
	if i < 0 {
		return 0, false
	}
	p := a.past[i]
	a.past = a.past[i:]
	return p.m, now.Sub(p.at) <= anchorMaxLagFactor*a.Lag
}

// Value is the anchor's estimate, e^m, and false while it is empty.
func (a OnlineAnchor) Value() (float64, bool) {
	if a.n == 0 {
		return 0, false
	}
	return math.Exp(a.m), true
}

// Readings is how many readings it has folded in.
func (a OnlineAnchor) Readings() int { return a.n }

// At is when it last observed.
func (a OnlineAnchor) At() time.Time { return a.at }

// Q is the anchor's band, in log units, at EstimateCoverage: the 80 %
// quantile of Student's t at the residuals' independent count less one (at
// least one; onlineT80, OnlineZ80 once many are held) times the weighted
// residual spread, and at least floor. A band read from under three
// effective residuals, their forgotten weight (a long gap forgets them,
// however many were read), is floor doubled: no spread is read from two
// (Calibrated is false).
//
// With a Lag, residuals scored a cycle apart share all but a cycle of their
// lag (a 5-minute lag at 15 s cycles overlaps 95 %), so their independent
// count is their weight times the cycle over the lag: t is read at that.
func (a OnlineAnchor) Q(floor float64) float64 {
	if !a.Calibrated() {
		return 2 * floor
	}
	independent := a.wv
	if a.Lag > 0 && a.step > 0 && a.step < a.Lag {
		independent *= a.step.Seconds() / a.Lag.Seconds()
	}
	return max(floor, onlineT80(max(1, independent-1))*math.Sqrt(a.v))
}

// Calibrated says the band is read from the anchor's own residuals: three
// effective ones at least. Otherwise Q is the floor doubled, untested.
func (a OnlineAnchor) Calibrated() bool { return a.nv > 0 && a.wv >= 3 }

// onlineT80 is Student's t two-sided 80 % quantile at dof degrees of
// freedom, by the first Cornish-Fisher term (z + (z³+z)/(4·dof)): within
// 10 % of the exact value from two degrees of freedom (under it: 1.705
// against 1.886 at two, 2.13 against 3.08 at one) and within 0.5 % from
// ten, and OnlineZ80 in the limit.
func onlineT80(dof float64) float64 {
	z := OnlineZ80
	return z + (z*z*z+z)/(4*dof)
}

// OnlineLine is a least-squares line y = Intercept + Slope·x fitted with
// exponential forgetting (recursive least squares with a forgetting factor,
// written as its forgotten sufficient statistics), time constant Tau.
type OnlineLine struct {
	Tau time.Duration
	at  time.Time
	// The forgotten sums of the weights, and of x, y, x², xy and y² by
	// weight.
	w, wx, wy, wxx, wxy, wyy float64
	// xmin and xmax are the least and greatest x read since the line
	// started.
	xmin, xmax float64
	n          int
}

// Observe folds the reading (x, y) at now into the line at weight 1.
func (l *OnlineLine) Observe(now time.Time, x, y float64) { l.ObserveWeighted(now, x, y, 1) }

// ObserveWeighted folds the reading (x, y) at now into the line at weight
// wt: a cycle that reads several pods, or reads a window that overlaps the
// one before, weighs its readings so that the effective count (NEff) counts
// independent readings, not rows. A reading with x or y not finite, y at or
// below 0, wt not positive and finite, or a now before the last reading (a
// clock that went back), changes nothing.
func (l *OnlineLine) ObserveWeighted(now time.Time, x, y, wt float64) {
	if !Finite(x) || !(y > 0) || math.IsInf(y, 0) || !(wt > 0) || math.IsInf(wt, 0) || l.n > 0 && now.Before(l.at) {
		return
	}
	if l.n > 0 {
		k := forget(l.at, now, l.Tau)
		l.w, l.wx, l.wy, l.wxx, l.wxy, l.wyy = l.w*k, l.wx*k, l.wy*k, l.wxx*k, l.wxy*k, l.wyy*k
		l.xmin, l.xmax = min(l.xmin, x), max(l.xmax, x)
	} else {
		l.xmin, l.xmax = x, x
	}
	l.at = now
	l.w += wt
	l.wx += wt * x
	l.wy += wt * y
	l.wxx += wt * x * x
	l.wxy += wt * x * y
	l.wyy += wt * y * y
	l.n++
}

// OnlineFit is what an OnlineLine supports now.
type OnlineFit struct {
	// Mean and MeanSE are the weighted mean of y and its standard error;
	// XMean and XSD the weighted mean and spread of x.
	Mean, MeanSE, XMean, XSD float64
	// XMin and XMax are the least and greatest x the line has read.
	XMin, XMax float64
	// Intercept, Slope and SlopeSE are the line; set only where Identified.
	Intercept, Slope, SlopeSE float64
	// NEff is the effective count of readings held: their forgotten
	// weight, Σw, so a line not read for a few time constants holds too
	// little to identify anything, as learned state ages.
	NEff float64
	// Identified says the slope is: NEff at least minEff and x spread, XSD
	// over XMean, at least minSpread. A line that is not identified is
	// still its mean, at the x it was read at.
	Identified bool
}

// Fit is the line's fit at now (forgetting applied up to now): its mean,
// always, and its slope where identified with at least minEff effective
// readings over a relative x spread of minSpread.
func (l OnlineLine) Fit(now time.Time, minEff, minSpread float64) (OnlineFit, bool) {
	if l.n == 0 || !(l.w > 0) {
		return OnlineFit{}, false
	}
	k := forget(l.at, now, l.Tau)
	w, wx, wy, wxx, wxy, wyy := l.w*k, l.wx*k, l.wy*k, l.wxx*k, l.wxy*k, l.wyy*k
	if !(w > 0) {
		// Forgotten past float64: nothing held.
		return OnlineFit{}, false
	}
	f := OnlineFit{Mean: wy / w, XMean: wx / w, XMin: l.xmin, XMax: l.xmax, NEff: w}
	vy := max(0, wyy/w-f.Mean*f.Mean)
	vx := max(0, wxx/w-f.XMean*f.XMean)
	f.XSD = math.Sqrt(vx)
	f.MeanSE = math.Sqrt(vy / f.NEff)
	if f.NEff < minEff || !(vx > 0) || !(f.XMean > 0) || f.XSD/f.XMean < minSpread {
		return f, true
	}
	cxy := wxy/w - f.XMean*f.Mean
	f.Slope = cxy / vx
	f.Intercept = f.Mean - f.Slope*f.XMean
	// The residual variance about the line, over the effective count less
	// the two parameters.
	res := max(0, vy-f.Slope*cxy)
	if dof := f.NEff - 2; dof > 0 {
		f.SlopeSE = math.Sqrt(res / dof / vx)
	} else {
		return f, true
	}
	f.Identified = true
	return f, true
}

// Covers says x lies inside the range the line learned: within two spreads
// of its weighted mean, and between the least and greatest x it read (a
// skewed spread reaches past what was seen on one side), so false for NaN.
func (f OnlineFit) Covers(x float64) bool {
	return x >= max(f.XMean-2*f.XSD, f.XMin) && x <= min(f.XMean+2*f.XSD, f.XMax)
}

// forget is the weight a reading made at from keeps at now under time
// constant tau: 1 with no tau or no time passed.
func forget(from, now time.Time, tau time.Duration) float64 {
	dt := now.Sub(from)
	if tau <= 0 || dt <= 0 {
		return 1
	}
	return math.Exp(-dt.Seconds() / tau.Seconds())
}
